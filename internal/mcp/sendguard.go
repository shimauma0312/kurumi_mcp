package mcp

import (
	"crypto/sha256"
	"fmt"
	"sync"
	"time"
)

const (
	// 1分あたりの既定の投稿上限。
	DefaultSendLimitPerMinute = 6
	// 1日あたりの既定の投稿上限。
	DefaultSendLimitPerDay = 100

	// 同一内容の再投稿を拒否する期間。ルーティンの再試行や暴走ループによる連投を防ぐ。
	duplicateWindow = 10 * time.Minute
	rateWindow      = time.Minute
	dayWindow       = 24 * time.Hour
)

// 投稿の予約記録。
type sendReservation struct {
	id uint64
	at time.Time
}

// 書き込みツールの暴走を抑える投稿ガード。
// プロンプトインジェクション、再試行ループ、トークン漏えいのいずれでも、
// 固定チャンネルへ短時間に大量投稿されないよう、サーバー側で件数と重複を制限する。
// 状態はプロセス内メモリのみで、再起動で初期化される。
type sendGuard struct {
	mu        sync.Mutex
	now       func() time.Time
	perMinute int
	perDay    int
	nextID    uint64
	sent      []sendReservation
	recent    map[[sha256.Size]byte]sendReservation
}

// 件数上限つきの投稿ガードを生成。
func newSendGuard(perMinute, perDay int) *sendGuard {
	return &sendGuard{
		now:       time.Now,
		perMinute: perMinute,
		perDay:    perDay,
		recent:    make(map[[sha256.Size]byte]sendReservation),
	}
}

// 投稿枠を予約。上限超過または重複なら拒否理由を返す。
// 返す関数は、Discordへの送信に失敗したときに枠を戻すために呼ぶ。
func (g *sendGuard) reserve(fingerprint string) (func(), error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	now := g.now()
	g.prune(now)

	key := sha256.Sum256([]byte(fingerprint))
	if previous, ok := g.recent[key]; ok {
		wait := previous.at.Add(duplicateWindow).Sub(now)
		return nil, fmt.Errorf("duplicate post rejected: identical content was sent recently; change the content or retry in %s", roundUp(wait))
	}

	// 直近1分の件数を新しい順に数える。
	inMinute := 0
	var oldestInMinute time.Time
	for i := len(g.sent) - 1; i >= 0; i-- {
		if now.Sub(g.sent[i].at) >= rateWindow {
			break
		}
		inMinute++
		oldestInMinute = g.sent[i].at
	}
	if inMinute >= g.perMinute {
		wait := oldestInMinute.Add(rateWindow).Sub(now)
		return nil, fmt.Errorf("send rate limit exceeded: at most %d posts per minute; retry in %s", g.perMinute, roundUp(wait))
	}
	if len(g.sent) >= g.perDay {
		wait := g.sent[0].at.Add(dayWindow).Sub(now)
		return nil, fmt.Errorf("send rate limit exceeded: at most %d posts per day; retry in %s", g.perDay, roundUp(wait))
	}

	g.nextID++
	reservation := sendReservation{id: g.nextID, at: now}
	g.sent = append(g.sent, reservation)
	g.recent[key] = reservation

	release := func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		for i, item := range g.sent {
			if item.id == reservation.id {
				g.sent = append(g.sent[:i], g.sent[i+1:]...)
				break
			}
		}
		if current, ok := g.recent[key]; ok && current.id == reservation.id {
			delete(g.recent, key)
		}
	}
	return release, nil
}

// 期限切れの記録を削除。
func (g *sendGuard) prune(now time.Time) {
	cut := 0
	for cut < len(g.sent) && now.Sub(g.sent[cut].at) >= dayWindow {
		cut++
	}
	if cut > 0 {
		g.sent = append(g.sent[:0], g.sent[cut:]...)
	}
	for key, item := range g.recent {
		if now.Sub(item.at) >= duplicateWindow {
			delete(g.recent, key)
		}
	}
}

// 待ち時間を秒単位へ切り上げて表示。
func roundUp(d time.Duration) time.Duration {
	if d < time.Second {
		return time.Second
	}
	return d.Truncate(time.Second) + time.Second
}
