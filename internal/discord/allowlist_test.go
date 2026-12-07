package discord

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/shimauma0312/kurumi_mcp/internal/linkpreview"
)

// 許可リスト設定時に、リンクと明示された画像のホストを限定することを検証。
// 拒否はDiscordへのリクエストとOGP取得の前に行い、サブドメインは許可し、
// 「evilexample.com」のように末尾だけが一致するホストは許可しない。
func TestSendEmbedEnforcesAllowedURLHosts(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"999","channel_id":"123"}`))
	}))
	defer server.Close()

	preview := &fakeLinkPreviewFetcher{}
	client, err := NewClient(server.Client(), server.URL, "test-token", "123", "",
		WithLinkPreview(preview),
		WithAllowedURLHosts([]string{"news.example.com", "*.Example.org"}),
	)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		link    string
		image   string
		wantErr string
	}{
		{name: "exact host", link: "https://news.example.com/a?id=1"},
		{name: "subdomain", link: "https://www.news.example.com/a"},
		{name: "wildcard entry matches apex", link: "https://example.org/a"},
		{name: "uppercase host and trailing dot", link: "https://NEWS.EXAMPLE.COM./a"},
		{name: "unlisted host", link: "https://attacker.example.net/?q=secret", wantErr: "link URL"},
		{name: "suffix only match", link: "https://evilnews.example.com.attacker.net/a", wantErr: "link URL"},
		{name: "label boundary", link: "https://evilnews.example.com/a", wantErr: "link URL"},
		{name: "explicit image on unlisted host", link: "https://news.example.com/a", image: "https://attacker.example.net/p.png?d=secret", wantErr: "image URL"},
		{name: "explicit image on allowed host", link: "https://news.example.com/a", image: "https://img.example.org/p.png"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requests = 0
			preview.calls = 0
			_, err := client.SendEmbed(context.Background(), Embed{
				Title: "t", Description: "d", Color: "#5865F2", LinkURL: tt.link, ImageURL: tt.image,
			})
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("SendEmbed() error = %v, want success", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("SendEmbed() error = %v, want %q rejection", err, tt.wantErr)
			}
			if requests != 0 || preview.calls != 0 {
				t.Fatalf("rejected embed reached Discord (%d) or OGP fetch (%d)", requests, preview.calls)
			}
		})
	}
}

// 許可リスト未設定なら従来どおり任意の公開ホストを受け付けることを検証(後方互換)。
func TestSendEmbedWithoutAllowlistAcceptsAnyHost(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"999","channel_id":"123"}`))
	}))
	defer server.Close()

	client, err := NewClient(server.Client(), server.URL, "test-token", "123", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.SendEmbed(context.Background(), Embed{
		Title: "t", Description: "d", Color: "#5865F2", LinkURL: "https://anything.example.net/a",
	}); err != nil {
		t.Fatalf("SendEmbed() error = %v, want success without allowlist", err)
	}
}

// OGP由来の画像URLには許可リストを適用しないことを検証。
// 許可済みページが指す画像は、画像用CDNが別ドメインでも表示できる。
func TestSendEmbedAllowsPreviewImageOutsideAllowlist(t *testing.T) {
	var received createMessageRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&received)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"999","channel_id":"123"}`))
	}))
	defer server.Close()

	preview := &fakeLinkPreviewFetcher{metadata: linkpreview.Metadata{ImageURL: "https://cdn.other.example/og.png"}}
	client, err := NewClient(server.Client(), server.URL, "test-token", "123", "",
		WithLinkPreview(preview), WithAllowedURLHosts([]string{"news.example.com"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.SendEmbed(context.Background(), Embed{
		Title: "t", Description: "d", Color: "#5865F2", LinkURL: "https://news.example.com/a",
	}); err != nil {
		t.Fatal(err)
	}
	if len(received.Embeds) != 1 || received.Embeds[0].Image == nil || received.Embeds[0].Image.URL != "https://cdn.other.example/og.png" {
		t.Fatalf("embed image = %#v, want OGP image kept", received.Embeds)
	}
}

// 長すぎるURLを、Discordへの送信やOGP取得の前に拒否することを検証。
func TestSendEmbedRejectsOverlongURLs(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
	}))
	defer server.Close()

	preview := &fakeLinkPreviewFetcher{}
	client, err := NewClient(server.Client(), server.URL, "test-token", "123", "", WithLinkPreview(preview))
	if err != nil {
		t.Fatal(err)
	}
	long := "https://news.example.com/" + strings.Repeat("a", maxURLLength)
	for name, embed := range map[string]Embed{
		"link":  {Title: "t", Description: "d", Color: "#5865F2", LinkURL: long},
		"image": {Title: "t", Description: "d", Color: "#5865F2", ImageURL: long},
	} {
		if _, err := client.SendEmbed(context.Background(), embed); err == nil || !strings.Contains(err.Error(), "at most") {
			t.Errorf("%s: error = %v, want length rejection", name, err)
		}
	}
	if requests != 0 || preview.calls != 0 {
		t.Fatalf("overlong URL reached Discord (%d) or OGP fetch (%d)", requests, preview.calls)
	}
}

// 不正な許可ホスト指定を、クライアント生成時に拒否することを検証。
func TestWithAllowedURLHostsRejectsInvalidEntries(t *testing.T) {
	for _, entry := range []string{"", "localhost", "https://example.com", "example.com/path", "user@example.com", "example.com:443"} {
		if _, err := NewClient(http.DefaultClient, "https://discord.example/api", "t", "1", "", WithAllowedURLHosts([]string{entry})); err == nil {
			t.Errorf("entry %q accepted, want rejection", entry)
		}
	}
}
