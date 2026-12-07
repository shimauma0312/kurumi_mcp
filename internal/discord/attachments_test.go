package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testPNG(t *testing.T) []byte {
	t.Helper()
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func testJPEG(t *testing.T) []byte {
	t.Helper()
	var buffer bytes.Buffer
	if err := jpeg.Encode(&buffer, image.NewRGBA(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

// テスト用のCDNを許可する取得クライアント。httptestのTLSサーバーのホストだけを許可する。
func newCDNTestClient(t *testing.T, cdn *httptest.Server) *Client {
	t.Helper()
	cdnURL, err := url.Parse(cdn.URL)
	if err != nil {
		t.Fatal(err)
	}
	allow := func(u *url.URL) bool {
		return u != nil && u.Scheme == "https" && u.Host == cdnURL.Host
	}
	client, err := NewClient(http.DefaultClient, "https://discord.test/api", "test-token", "123", "",
		withImageFetcherForTest(allow, cdn.Client().Transport))
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func imageAttachment(rawURL string) Attachment {
	return Attachment{ID: "a1", Filename: "pic.png", ContentType: "image/png", Size: 100, Width: 2, Height: 2, IsImage: true, url: rawURL}
}

// 添付のメタデータだけが公開され、署名付きURLが出力へ現れないことを検証。
func TestReadRecentMessagesParsesAttachments(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{
			"id":"1","author":{"username":"user1","bot":false},"content":"見て","timestamp":"t","embeds":[],
			"attachments":[
				{"id":"10","filename":"cat.png","content_type":"image/png","size":1234,"width":800,"height":600,
				 "url":"https://cdn.discordapp.com/attachments/1/10/cat.png?ex=1&hm=SECRETSIG","proxy_url":"https://media.discordapp.net/attachments/1/10/cat.png?ex=1&hm=SECRETSIG"},
				{"id":"11","filename":"memo.pdf","content_type":"application/pdf","size":99,"url":"https://cdn.discordapp.com/x","proxy_url":"https://media.discordapp.net/x"}
			]}, {"id":"2","author":{"username":"a"},"content":"","timestamp":"t","embeds":[]}]`))
	}))
	defer server.Close()
	client, err := NewClient(server.Client(), server.URL, "test-token", "123", "")
	if err != nil {
		t.Fatal(err)
	}
	messages, err := client.ReadRecentMessages(context.Background(), MaxRecentMessages)
	if err != nil {
		t.Fatal(err)
	}
	// 古い順なので、添付なしの"2"が先。添付なしでも空配列になる。
	if messages[0].Attachments == nil || len(messages[0].Attachments) != 0 {
		t.Errorf("attachments without files = %#v, want empty slice", messages[0].Attachments)
	}
	attachments := messages[1].Attachments
	if len(attachments) != 2 {
		t.Fatalf("attachments = %#v", attachments)
	}
	first := attachments[0]
	if first.ID != "10" || first.Filename != "cat.png" || first.ContentType != "image/png" || first.Size != 1234 || first.Width != 800 || first.Height != 600 || !first.IsImage {
		t.Errorf("image attachment = %#v", first)
	}
	if attachments[1].IsImage {
		t.Errorf("pdf attachment is_image = true")
	}
	encoded, err := json.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{"SECRETSIG", "cdn.discordapp.com", "media.discordapp.net", "proxy_url", `"url"`} {
		if strings.Contains(string(encoded), leaked) {
			t.Errorf("JSON exposes %q: %s", leaked, encoded)
		}
	}
}

// 画像をバイト列から判定したMIMEで取得し、Botの認証情報をCDNへ送らないことを検証。
func TestFetchImageReturnsDetectedMIMEWithoutAuthorization(t *testing.T) {
	data := testJPEG(t)
	cdn := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("Authorization header was sent to the CDN")
		}
		// 申告は誤っていてもよい。判定はバイト列で行う。
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(data)
	}))
	defer cdn.Close()
	client := newCDNTestClient(t, cdn)

	image, reason, err := client.FetchImage(context.Background(), imageAttachment(cdn.URL+"/a.png?ex=1"), MaxTotalImageBytes)
	if err != nil || reason != "" {
		t.Fatalf("FetchImage = reason %q, err %v", reason, err)
	}
	if image.MIMEType != "image/jpeg" || !bytes.Equal(image.Data, data) {
		t.Errorf("image = %q (%d bytes)", image.MIMEType, len(image.Data))
	}
}

// 画像でないバイト列、SVG、巨大な応答、エラー応答を取得対象から外すことを検証。
func TestFetchImageSkipsUnsafeResponses(t *testing.T) {
	big := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, MaxImageBytes+10)...)
	cases := []struct {
		name   string
		body   []byte
		status int
		att    func(Attachment) Attachment
		budget int
		want   string
		hitCDN bool
	}{
		{name: "html", body: []byte("<html><script>alert(1)</script></html>"), want: SkipReasonUnsupportedType, hitCDN: true},
		{name: "svg body", body: []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), want: SkipReasonUnsupportedType, hitCDN: true},
		{name: "svg declared", body: testPNG(t), att: func(a Attachment) Attachment { a.ContentType = "image/svg+xml"; return a }, want: SkipReasonUnsupportedType},
		{name: "oversized", body: big, want: SkipReasonSizeLimit, hitCDN: true},
		{name: "declared oversized", body: testPNG(t), att: func(a Attachment) Attachment { a.Size = MaxImageBytes + 1; return a }, want: SkipReasonSizeLimit},
		{name: "declared size over remaining budget", body: testPNG(t), budget: 10, want: SkipReasonTotalSizeLimit},
		{name: "undeclared size over remaining budget", body: testPNG(t), budget: 10, att: func(a Attachment) Attachment { a.Size = 0; return a }, want: SkipReasonTotalSizeLimit, hitCDN: true},
		{name: "not found", body: []byte("no"), status: http.StatusNotFound, want: SkipReasonFetchFailed, hitCDN: true},
		{name: "not an image attachment", body: testPNG(t), att: func(a Attachment) Attachment { a.IsImage = false; return a }, want: SkipReasonUnsupportedType},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			cdn := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				_, _ = w.Write(tc.body)
			}))
			defer cdn.Close()
			client := newCDNTestClient(t, cdn)
			att := imageAttachment(cdn.URL + "/a.png")
			if tc.att != nil {
				att = tc.att(att)
			}
			budget := tc.budget
			if budget == 0 {
				budget = MaxTotalImageBytes
			}
			image, reason, err := client.FetchImage(context.Background(), att, budget)
			if err != nil {
				t.Fatal(err)
			}
			if reason != tc.want || len(image.Data) != 0 {
				t.Errorf("reason = %q (%d bytes), want %q", reason, len(image.Data), tc.want)
			}
			if tc.hitCDN != (hits.Load() > 0) {
				t.Errorf("CDN hits = %d, want hit=%v", hits.Load(), tc.hitCDN)
			}
		})
	}
}

// 許可外ホストには一切リクエストせず、許可ホストからのリダイレクトでも外部へ出ないことを検証。
func TestFetchImageRefusesDisallowedHosts(t *testing.T) {
	var otherHits atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherHits.Add(1)
		_, _ = w.Write(testPNG(t))
	}))
	defer other.Close()
	cdn := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/stolen.png", http.StatusFound)
	}))
	defer cdn.Close()
	client := newCDNTestClient(t, cdn)

	_, reason, err := client.FetchImage(context.Background(), imageAttachment(other.URL+"/a.png"), MaxTotalImageBytes)
	if err != nil || reason != SkipReasonDisallowedHost {
		t.Errorf("direct disallowed host: reason %q, err %v", reason, err)
	}
	_, reason, err = client.FetchImage(context.Background(), imageAttachment(cdn.URL+"/a.png"), MaxTotalImageBytes)
	if err != nil || reason != SkipReasonFetchFailed {
		t.Errorf("redirect to other host: reason %q, err %v", reason, err)
	}
	if otherHits.Load() != 0 {
		t.Errorf("disallowed host was requested %d times", otherHits.Load())
	}
}

// 本番の許可判定がhttpsとCDNの完全一致ホストだけを通すことを検証。
func TestIsAllowedImageURL(t *testing.T) {
	cases := map[string]bool{
		"https://cdn.discordapp.com/attachments/1/2/a.png?ex=1": true,
		"https://media.discordapp.net/attachments/1/2/a.png":    true,
		"https://CDN.discordapp.com/a.png":                      true,
		"http://cdn.discordapp.com/a.png":                       false,
		"https://cdn.discordapp.com:8443/a.png":                 false,
		"https://evil.cdn.discordapp.com/a.png":                 false,
		"https://cdn.discordapp.com.evil.example/a.png":         false,
		"https://discordapp.com/a.png":                          false,
		"https://user@cdn.discordapp.com/a.png":                 false,
		"https://example.com/cdn.discordapp.com":                false,
		"ftp://cdn.discordapp.com/a.png":                        false,
		"https://images-ext-1.discordapp.net/external/a/b.png":  false,
		"https://cdn.discordapp.com@evil.example/a.png":         false,
		"https://evil.example\\@cdn.discordapp.com/a.png":       false,
	}
	for raw, want := range cases {
		parsed, err := url.Parse(raw)
		if err != nil {
			if want {
				t.Errorf("%s: parse error %v", raw, err)
			}
			continue
		}
		if got := isAllowedImageURL(parsed); got != want {
			t.Errorf("isAllowedImageURL(%q) = %v, want %v", raw, got, want)
		}
	}
	// NewClientの既定設定が本番判定を使うこと。
	client, err := NewClient(http.DefaultClient, "https://discord.test/api", "t", "1", "")
	if err != nil {
		t.Fatal(err)
	}
	other, _ := url.Parse("https://example.com/a.png")
	if client.imageAllow(other) {
		t.Error("default client allows example.com")
	}
}

// 長辺が大きい画像は縮小用URLへwidth/heightを付けて取得し、署名クエリを保持することを検証。
func TestDownscaledURLPreservesSignature(t *testing.T) {
	att := Attachment{Width: 3136, Height: 1568, proxyURL: "https://media.discordapp.net/attachments/1/2/a.png?ex=abc&is=def&hm=ghi&width=1&keep=%26x"}
	got := downscaledURL(att)
	parsed, err := url.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	if query.Get("width") != "1568" || query.Get("height") != "784" {
		t.Errorf("size params = %s x %s, want 1568 x 784 (%q)", query.Get("width"), query.Get("height"), got)
	}
	if query.Get("ex") != "abc" || query.Get("is") != "def" || query.Get("hm") != "ghi" || query.Get("keep") != "&x" {
		t.Errorf("signature params were not preserved: %q", got)
	}
	if parsed.Host != "media.discordapp.net" || parsed.Path != "/attachments/1/2/a.png" {
		t.Errorf("host/path changed: %q", got)
	}
	// 縮小不要、または縮小できない場合は空。
	for _, small := range []Attachment{
		{Width: 1568, Height: 1000, proxyURL: att.proxyURL},
		{Width: 3000, Height: 2000},
		{Height: 3000, proxyURL: att.proxyURL},
	} {
		if got := downscaledURL(small); got != "" {
			t.Errorf("downscaledURL(%+v) = %q, want empty", small, got)
		}
	}
}

// 大きい画像はプロキシへ縮小指定して取得し、失敗した場合だけ元URLへ1回フォールバックすることを検証。
func TestFetchImageDownscalesAndFallsBack(t *testing.T) {
	data := testPNG(t)
	for _, proxyFails := range []bool{false, true} {
		var proxyQuery url.Values
		var proxyHits, originalHits atomic.Int32
		cdn := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/proxy/") {
				proxyHits.Add(1)
				proxyQuery = r.URL.Query()
				if proxyFails {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
			} else {
				originalHits.Add(1)
			}
			_, _ = w.Write(data)
		}))
		client := newCDNTestClient(t, cdn)
		att := imageAttachment(cdn.URL + "/orig/a.png?hm=orig")
		att.Width, att.Height = 4000, 3000
		att.proxyURL = cdn.URL + "/proxy/a.png?hm=prox"

		image, reason, err := client.FetchImage(context.Background(), att, MaxTotalImageBytes)
		cdn.Close()
		if err != nil || reason != "" || image.MIMEType != "image/png" {
			t.Fatalf("proxyFails=%v: reason %q, err %v", proxyFails, reason, err)
		}
		if proxyHits.Load() != 1 || proxyQuery.Get("width") != "1568" || proxyQuery.Get("height") != "1176" || proxyQuery.Get("hm") != "prox" {
			t.Errorf("proxyFails=%v: proxy hits %d, query %v", proxyFails, proxyHits.Load(), proxyQuery)
		}
		if wantOriginal := int32(0); proxyFails {
			wantOriginal = 1
			if originalHits.Load() != wantOriginal {
				t.Errorf("original hits = %d, want 1 after proxy failure", originalHits.Load())
			}
		} else if originalHits.Load() != 0 {
			t.Errorf("original URL was fetched although the proxy succeeded")
		}
	}
}

// コンテキストの中断で取得を止め、エラーとして返すことを検証。
func TestFetchImageHonorsContextCancellation(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	cdn := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer cdn.Close()
	defer close(release)
	client := newCDNTestClient(t, cdn)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	done := make(chan error, 1)
	go func() {
		_, _, err := client.FetchImage(ctx, imageAttachment(cdn.URL+"/a.png"), MaxTotalImageBytes)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || ctx.Err() == nil {
			t.Errorf("err = %v, want context cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("FetchImage did not stop after cancellation")
	}
}
