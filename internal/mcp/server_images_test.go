package mcp

import (
	"context"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shimauma0312/kurumi_mcp/internal/discord"
)

// 画像取得を記録するテスト用のDiscord層。ファイル名ごとに結果を差し替える。
type imageSender struct {
	countingSender
	history  func() []discord.RecentMessage
	images   map[string]discord.Image
	reasons  map[string]string
	fetchErr error
	fetched  []string
	budgets  []int
}

func (s *imageSender) ReadRecentMessages(_ context.Context, _ int) ([]discord.RecentMessage, error) {
	return s.history(), nil
}

func (s *imageSender) FetchImage(_ context.Context, attachment discord.Attachment, maxBytes int) (discord.Image, string, error) {
	s.fetched = append(s.fetched, attachment.Filename)
	s.budgets = append(s.budgets, maxBytes)
	if s.fetchErr != nil {
		return discord.Image{}, "", s.fetchErr
	}
	if reason := s.reasons[attachment.Filename]; reason != "" {
		return discord.Image{}, reason, nil
	}
	return s.images[attachment.Filename], "", nil
}

func newImageSender() *imageSender {
	png := func(n int) discord.Image { return discord.Image{Data: make([]byte, n), MIMEType: "image/png"} }
	return &imageSender{
		history: func() []discord.RecentMessage {
			img := func(name string) discord.Attachment {
				return discord.Attachment{ID: name, Filename: name, ContentType: "image/png", Size: 10, IsImage: true}
			}
			return []discord.RecentMessage{
				{ID: "1", AuthorName: "一郎", Attachments: []discord.Attachment{img("a.png")}},
				{ID: "2", AuthorName: "二郎", Attachments: []discord.Attachment{img("b.png"), {ID: "p", Filename: "notes.pdf", ContentType: "application/pdf"}}},
				{ID: "3", AuthorName: "三\n郎", Attachments: []discord.Attachment{img("c.png"), img("d.png")}},
			}
		},
		images:  map[string]discord.Image{"a.png": png(1), "b.png": png(20), "c.png": png(300), "d.png": png(4000)},
		reasons: map[string]string{"c.png": discord.SkipReasonFetchFailed},
	}
}

func callRead(t *testing.T, sender DiscordService, args map[string]any, options ...ServerOption) *mcpsdk.CallToolResult {
	t.Helper()
	session := connectTestClient(t, NewServer(sender, "#5865F2", testInstructions, "", options...))
	result, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: readMessagesToolName, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func attachmentState(t *testing.T, result *mcpsdk.CallToolResult) map[string]map[string]any {
	t.Helper()
	structured, ok := result.StructuredContent.(map[string]any)
	if !ok {
		t.Fatalf("structuredContent = %#v", result.StructuredContent)
	}
	state := map[string]map[string]any{}
	for _, message := range structured["messages"].([]any) {
		for _, attachment := range message.(map[string]any)["attachments"].([]any) {
			item := attachment.(map[string]any)
			state[item["filename"].(string)] = item
		}
	}
	return state
}

// include_imagesを省略すると画像取得をせず、メタデータだけをこれまで通りの1ブロックで返すことを検証。
func TestReadRecentMessagesWithoutImagesDoesNotFetch(t *testing.T) {
	sender := newImageSender()
	result := callRead(t, sender, map[string]any{}, WithReadOnly())
	if result.IsError {
		t.Fatalf("error: %s", resultText(result))
	}
	if len(sender.fetched) != 0 {
		t.Errorf("fetched %v without include_images", sender.fetched)
	}
	if len(result.Content) != 1 {
		t.Fatalf("content blocks = %d, want 1", len(result.Content))
	}
	state := attachmentState(t, result)
	if len(state) != 5 || state["a.png"]["is_image"] != true || state["notes.pdf"]["is_image"] != false {
		t.Errorf("attachments = %#v", state)
	}
	for name, item := range state {
		if _, ok := item["image_index"]; ok {
			t.Errorf("%s has image_index without include_images", name)
		}
		if _, ok := item["image_skipped_reason"]; ok {
			t.Errorf("%s has image_skipped_reason without include_images", name)
		}
	}
}

// 新しい投稿の画像から順に、説明テキスト→画像の並びで返し、番号と省略理由をJSONへ載せることを検証。
// 読み取り専用モードでも使えること、max_imagesで枚数が制限されること、合計バイト数の残りが渡ることも確認する。
func TestReadRecentMessagesReturnsImageBlocks(t *testing.T) {
	sender := newImageSender()
	result := callRead(t, sender, map[string]any{"include_images": true, "max_images": 2}, WithReadOnly())
	if result.IsError {
		t.Fatalf("error: %s", resultText(result))
	}
	// 新しい投稿から順: c.png(失敗) → d.png(1枚目) → b.png(2枚目) → a.pngは上限。
	if got := strings.Join(sender.fetched, ","); got != "c.png,d.png,b.png" {
		t.Errorf("fetch order = %s", got)
	}
	if want := []int{discord.MaxTotalImageBytes, discord.MaxTotalImageBytes, discord.MaxTotalImageBytes - 4000}; len(sender.budgets) != 3 || sender.budgets[1] != want[1] || sender.budgets[2] != want[2] {
		t.Errorf("budgets = %v, want %v", sender.budgets, want)
	}
	if len(result.Content) != 5 {
		t.Fatalf("content blocks = %d, want 5", len(result.Content))
	}
	label1, ok1 := result.Content[1].(*mcpsdk.TextContent)
	image1, ok2 := result.Content[2].(*mcpsdk.ImageContent)
	label2, ok3 := result.Content[3].(*mcpsdk.TextContent)
	image2, ok4 := result.Content[4].(*mcpsdk.ImageContent)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		t.Fatalf("block types = %T %T %T %T", result.Content[1], result.Content[2], result.Content[3], result.Content[4])
	}
	if label1.Text != "画像 1: message_id=3, author=三 郎, filename=d.png" || len(image1.Data) != 4000 || image1.MIMEType != "image/png" {
		t.Errorf("first image = %q (%d bytes, %s)", label1.Text, len(image1.Data), image1.MIMEType)
	}
	if label2.Text != "画像 2: message_id=2, author=二郎, filename=b.png" || len(image2.Data) != 20 {
		t.Errorf("second image = %q (%d bytes)", label2.Text, len(image2.Data))
	}

	state := attachmentState(t, result)
	if state["d.png"]["image_index"] != float64(1) || state["b.png"]["image_index"] != float64(2) {
		t.Errorf("image_index: d=%v b=%v", state["d.png"]["image_index"], state["b.png"]["image_index"])
	}
	if state["c.png"]["image_skipped_reason"] != discord.SkipReasonFetchFailed || state["a.png"]["image_skipped_reason"] != discord.SkipReasonLimitReached {
		t.Errorf("skip reasons: c=%v a=%v", state["c.png"]["image_skipped_reason"], state["a.png"]["image_skipped_reason"])
	}
	if _, ok := state["notes.pdf"]["image_skipped_reason"]; ok {
		t.Error("non-image attachment has a skip reason")
	}
}

// max_imagesの範囲外と、画像取得の中断が、ツールのエラーになることを検証。
func TestReadRecentMessagesImageErrors(t *testing.T) {
	for _, max := range []int{-1, 5} {
		sender := newImageSender()
		result := callRead(t, sender, map[string]any{"include_images": true, "max_images": max})
		if !result.IsError || len(sender.fetched) != 0 {
			t.Errorf("max_images=%d: isError=%v fetched=%v", max, result.IsError, sender.fetched)
		}
	}
	sender := newImageSender()
	sender.fetchErr = context.Canceled
	if result := callRead(t, sender, map[string]any{"include_images": true}); !result.IsError {
		t.Error("cancellation did not produce a tool error")
	}
}

// 画像取得に対応しないDiscord層でも、include_imagesで失敗せず理由つきで返すことを検証。
func TestReadRecentMessagesWithoutImageFetcher(t *testing.T) {
	sender := &historySender{messages: []discord.RecentMessage{{ID: "1", Attachments: []discord.Attachment{{Filename: "a.png", IsImage: true}}}}}
	result := callRead(t, sender, map[string]any{"include_images": true})
	if result.IsError || len(result.Content) != 1 {
		t.Fatalf("isError=%v blocks=%d", result.IsError, len(result.Content))
	}
	if reason := attachmentState(t, result)["a.png"]["image_skipped_reason"]; reason != discord.SkipReasonFetchFailed {
		t.Errorf("reason = %v", reason)
	}
}

// ツール説明が、画像を見たいときだけinclude_imagesを使うよう案内していることを検証。
func TestReadToolDescriptionMentionsImages(t *testing.T) {
	session := connectTestClient(t, NewServer(&countingSender{}, "#5865F2", testInstructions, ""))
	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == readMessagesToolName {
			if !strings.Contains(tool.Description, "include_images=true") || !strings.Contains(tool.Description, "文脈を多く消費") {
				t.Errorf("description = %q", tool.Description)
			}
			return
		}
	}
	t.Fatal("read tool not found")
}
