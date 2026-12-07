package discord

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// 画像1枚あたりと、1回の呼び出し全体で受け取る最大バイト数。
	MaxImageBytes      = 4 << 20
	MaxTotalImageBytes = 12 << 20
	// 長辺がこの値を超える画像は、DiscordのメディアプロキシでこのサイズへWHを縮小して取得する。
	maxImageEdge = 1568
	// 画像1枚あたりの取得にかける合計時間(リダイレクトを含む)。
	imageFetchTimeout = 15 * time.Second
	maxImageRedirects = 2
)

// 画像を取得しなかった理由。MCPの出力へそのまま載せる。
const (
	SkipReasonSizeLimit       = "size_limit"
	SkipReasonTotalSizeLimit  = "total_size_limit"
	SkipReasonUnsupportedType = "unsupported_type"
	SkipReasonDisallowedHost  = "disallowed_host"
	SkipReasonFetchFailed     = "fetch_failed"
	SkipReasonLimitReached    = "image_limit_reached"
)

// 画像取得を許可するDiscord CDNのホスト。サブドメインは許可しない。
var allowedImageHosts = map[string]bool{
	"cdn.discordapp.com":   true,
	"media.discordapp.net": true,
}

// メッセージの添付ファイル。署名付きのurlとproxy_urlはMCPへ出さないため、非公開フィールドで保持する。
type Attachment struct {
	ID          string `json:"id" jsonschema:"添付ファイルID"`
	Filename    string `json:"filename" jsonschema:"ファイル名"`
	ContentType string `json:"content_type,omitempty" jsonschema:"Discordが申告したMIMEタイプ"`
	Size        int    `json:"size" jsonschema:"バイト数"`
	Width       int    `json:"width,omitempty" jsonschema:"画像の幅(px)"`
	Height      int    `json:"height,omitempty" jsonschema:"画像の高さ(px)"`
	IsImage     bool   `json:"is_image" jsonschema:"画像添付か"`
	// include_images=trueで画像ブロックとして返した場合の、1始まりの通し番号。
	ImageIndex int `json:"image_index,omitempty" jsonschema:"返した画像ブロックの通し番号(1始まり)。画像として返した場合のみ。"`
	// 画像なのに返さなかった理由。
	ImageSkippedReason string `json:"image_skipped_reason,omitempty" jsonschema:"画像を返さなかった理由。include_imagesがtrueで画像添付を返せなかった場合のみ。"`

	url      string
	proxyURL string
}

// 取得した画像。MIMEタイプはバイト列から判定した値。
type Image struct {
	Data     []byte
	MIMEType string
}

// Discord APIの添付ファイル受信用。
type channelAttachment struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int    `json:"size"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	URL         string `json:"url"`
	ProxyURL    string `json:"proxy_url"`
}

func newAttachment(raw channelAttachment) Attachment {
	contentType := strings.ToLower(strings.TrimSpace(raw.ContentType))
	return Attachment{
		ID:          raw.ID,
		Filename:    raw.Filename,
		ContentType: raw.ContentType,
		Size:        raw.Size,
		Width:       raw.Width,
		Height:      raw.Height,
		// content_typeがない古い添付でも、幅と高さがあれば画像として扱う。
		IsImage:  strings.HasPrefix(contentType, "image/") || (contentType == "" && raw.Width > 0 && raw.Height > 0),
		url:      raw.URL,
		proxyURL: raw.ProxyURL,
	}
}

// 画像のバイト列から許可するMIMEタイプを判定。SVGなどは許可しない。
func detectImageMIME(data []byte) (string, bool) {
	mime := http.DetectContentType(data)
	switch mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return mime, true
	}
	return "", false
}

// 画像取得を許可するURLか。httpsかつホストがDiscord CDNと完全一致する場合だけ通す。
func isAllowedImageURL(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil {
		return false
	}
	// u.Hostはポート付きのため、ポート指定も拒否される。
	return allowedImageHosts[strings.ToLower(u.Host)]
}

// 画像取得専用のHTTPクライアント。Discord APIとは別にして、Bot Tokenを一切送らない。
// リダイレクト先も許可ホストに限定する。
func newImageHTTPClient(allow func(*url.URL) bool, transport http.RoundTripper) *http.Client {
	return &http.Client{
		Timeout:   imageFetchTimeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxImageRedirects {
				return errors.New("too many redirects")
			}
			if !allow(req.URL) {
				return errors.New("redirect target is not allowed")
			}
			return nil
		},
	}
}

// テスト用。許可ホスト判定と通信路を差し替える。本番のNewClientでは使わない。
func withImageFetcherForTest(allow func(*url.URL) bool, transport http.RoundTripper) ClientOption {
	return func(client *Client) error {
		client.imageAllow = allow
		client.imageClient = newImageHTTPClient(allow, transport)
		return nil
	}
}

// 長辺がmaxImageEdgeを超える画像を縮小するためのプロキシURLを返す。
// 既存の署名クエリは保持し、width/heightだけを上書きする。縮小不要または不可なら空文字。
func downscaledURL(att Attachment) string {
	long := att.Width
	if att.Height > long {
		long = att.Height
	}
	if att.proxyURL == "" || att.Width <= 0 || att.Height <= 0 || long <= maxImageEdge {
		return ""
	}
	parsed, err := url.Parse(att.proxyURL)
	if err != nil {
		return ""
	}
	width := (att.Width*maxImageEdge + long/2) / long
	height := (att.Height*maxImageEdge + long/2) / long
	if width < 1 {
		width = 1
	}
	if height < 1 {
		height = 1
	}
	query := parsed.Query()
	query.Set("width", strconv.Itoa(width))
	query.Set("height", strconv.Itoa(height))
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

// 画像添付を取得する。maxBytesは今回受け取れる残りのバイト数。
// 取得しなかった場合は理由(SkipReason*)を返す。エラーはコンテキストの中断だけ。
// URLやクエリは署名を含むため、エラーやログへ出さない。
func (c *Client) FetchImage(ctx context.Context, att Attachment, maxBytes int) (Image, string, error) {
	if maxBytes <= 0 {
		return Image{}, SkipReasonTotalSizeLimit, nil
	}
	limit := MaxImageBytes
	if maxBytes < limit {
		limit = maxBytes
	}
	// 上限超過を示す理由は、残り容量で切られたか単体上限かで変える。
	overflowReason := SkipReasonSizeLimit
	if limit < MaxImageBytes {
		overflowReason = SkipReasonTotalSizeLimit
	}

	// 申告が画像でない・SVGの場合は取得しない。最終判定はバイト列で行う。
	contentType := strings.ToLower(strings.TrimSpace(att.ContentType))
	if !att.IsImage || strings.HasPrefix(contentType, "image/svg") {
		return Image{}, SkipReasonUnsupportedType, nil
	}

	// 縮小用プロキシ、元URLの順に試す。縮小できる画像は元サイズが大きくても試す。
	var candidates []string
	if scaled := downscaledURL(att); scaled != "" {
		candidates = append(candidates, scaled)
	}
	if att.url != "" && (att.Size <= 0 || att.Size <= limit) {
		candidates = append(candidates, att.url)
	}
	if len(candidates) == 0 {
		if att.url == "" {
			return Image{}, SkipReasonFetchFailed, nil
		}
		return Image{}, overflowReason, nil
	}

	reason := SkipReasonFetchFailed
	for _, candidate := range candidates {
		image, failReason, err := c.fetchImageOnce(ctx, candidate, limit, overflowReason)
		if err != nil {
			return Image{}, "", err
		}
		if failReason == "" {
			return image, "", nil
		}
		// ホストが許可外のURLは、フォールバックでも同じ扱いにする。
		reason = failReason
	}
	return Image{}, reason, nil
}

// 1つのURLから画像を取得。失敗理由は文字列で返し、コンテキスト中断だけエラーにする。
func (c *Client) fetchImageOnce(ctx context.Context, raw string, limit int, overflowReason string) (Image, string, error) {
	parsed, err := url.Parse(raw)
	if err != nil || !c.imageAllow(parsed) {
		return Image{}, SkipReasonDisallowedHost, nil
	}
	// Authorizationを付けない。Discord APIのclientとは共有しない。
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return Image{}, SkipReasonFetchFailed, nil
	}
	req.Header.Set("User-Agent", "DiscordBot (walnut-mcp, 0.1.0)")
	req.Header.Set("Accept", "image/png,image/jpeg,image/gif,image/webp")

	resp, err := c.imageClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return Image{}, "", ctx.Err()
		}
		return Image{}, SkipReasonFetchFailed, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Image{}, SkipReasonFetchFailed, nil
	}
	if resp.ContentLength > int64(limit) {
		return Image{}, overflowReason, nil
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		if ctx.Err() != nil {
			return Image{}, "", ctx.Err()
		}
		return Image{}, SkipReasonFetchFailed, nil
	}
	if len(data) > limit {
		return Image{}, overflowReason, nil
	}
	mime, ok := detectImageMIME(data)
	if !ok {
		return Image{}, SkipReasonUnsupportedType, nil
	}
	return Image{Data: data, MIMEType: mime}, "", nil
}
