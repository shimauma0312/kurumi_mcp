package mcp

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 時刻を手で進められるテスト用のガードを生成。
func newTestGuard(perMinute, perDay int) (*sendGuard, *time.Time) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	guard := newSendGuard(perMinute, perDay)
	guard.now = func() time.Time { return now }
	return guard, &now
}

// 1分あたりの上限を超える投稿を拒否し、1分経過後に再び許可することを検証。
// 重複判定に当たらないよう、投稿ごとに内容を変える。
func TestSendGuardLimitsPerMinute(t *testing.T) {
	guard, now := newTestGuard(3, 100)

	for i := 0; i < 3; i++ {
		if _, err := guard.reserve(string(rune('a' + i))); err != nil {
			t.Fatalf("reserve %d: %v", i, err)
		}
	}
	_, err := guard.reserve("d")
	if err == nil || !strings.Contains(err.Error(), "per minute") {
		t.Fatalf("4th reserve error = %v, want per-minute limit", err)
	}

	// 59秒後はまだ拒否、60秒後は許可される。
	*now = now.Add(59 * time.Second)
	if _, err := guard.reserve("d"); err == nil {
		t.Fatal("reserve after 59s succeeded, want limit")
	}
	*now = now.Add(time.Second)
	if _, err := guard.reserve("d"); err != nil {
		t.Fatalf("reserve after 60s: %v", err)
	}
}

// 1日あたりの上限を、1分あたりの上限に当たらない間隔で投稿しても超えられないことを検証。
func TestSendGuardLimitsPerDay(t *testing.T) {
	guard, now := newTestGuard(10, 3)

	for i := 0; i < 3; i++ {
		if _, err := guard.reserve(string(rune('a' + i))); err != nil {
			t.Fatalf("reserve %d: %v", i, err)
		}
		*now = now.Add(2 * time.Minute)
	}
	_, err := guard.reserve("z")
	if err == nil || !strings.Contains(err.Error(), "per day") {
		t.Fatalf("reserve error = %v, want per-day limit", err)
	}

	// 最初の投稿から24時間が過ぎれば、その分の枠が空く。
	*now = now.Add(24 * time.Hour)
	if _, err := guard.reserve("z"); err != nil {
		t.Fatalf("reserve after 24h: %v", err)
	}
}

// 同一内容の再投稿を重複期間内は拒否し、期間後は許可することを検証。
func TestSendGuardRejectsDuplicates(t *testing.T) {
	guard, now := newTestGuard(10, 100)

	if _, err := guard.reserve("same"); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(5 * time.Minute)
	_, err := guard.reserve("same")
	if err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate reserve error = %v, want duplicate rejection", err)
	}
	if _, err := guard.reserve("different"); err != nil {
		t.Fatalf("different content rejected: %v", err)
	}
	*now = now.Add(duplicateWindow)
	if _, err := guard.reserve("same"); err != nil {
		t.Fatalf("same content after duplicate window: %v", err)
	}
}

// 送信失敗時にreleaseで枠と重複記録が戻り、正当な再試行が妨げられないことを検証。
func TestSendGuardReleaseRestoresQuotaAndDuplicate(t *testing.T) {
	guard, _ := newTestGuard(1, 1)

	release, err := guard.reserve("retry")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := guard.reserve("other"); err == nil {
		t.Fatal("second reserve succeeded, want limit while first is reserved")
	}
	release()
	if _, err := guard.reserve("retry"); err != nil {
		t.Fatalf("reserve after release: %v", err)
	}
}

// 多数の並行呼び出しでも、許可される件数が上限ちょうどになることを検証。
// 同時に届く連続リクエストで、確認と予約の間に割り込まれて上限を超えないこと。
func TestSendGuardIsExactUnderConcurrency(t *testing.T) {
	guard, _ := newTestGuard(50, 1000)

	var wg sync.WaitGroup
	var granted atomic.Int64
	for i := 0; i < 400; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			if _, err := guard.reserve(fmt.Sprintf("content-%d", n)); err == nil {
				granted.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if got := granted.Load(); got != 50 {
		t.Fatalf("granted = %d, want exactly 50", got)
	}
}

// 期限切れの記録が削除され、長時間動かしても内部記録が増え続けないことを検証。
func TestSendGuardPrunesExpiredRecords(t *testing.T) {
	guard, now := newTestGuard(60, 1000)

	for i := 0; i < 20; i++ {
		if _, err := guard.reserve(string(rune('a' + i))); err != nil {
			t.Fatal(err)
		}
	}
	*now = now.Add(25 * time.Hour)
	if _, err := guard.reserve("fresh"); err != nil {
		t.Fatal(err)
	}
	if len(guard.sent) != 1 || len(guard.recent) != 1 {
		t.Fatalf("records after prune: sent=%d recent=%d, want 1 each", len(guard.sent), len(guard.recent))
	}
}
