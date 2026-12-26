// Package keypool 管理多厂商 Key 池：优先级分组、平滑加权轮询、RPM 限制与自动冷却。
package keypool

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/Babanmei/magpie/ai-gateway/internal/crypto"
	"github.com/Babanmei/magpie/ai-gateway/internal/llm"
)

// Record 是 provider_keys 中一条 active 记录。
type Record struct {
	llm.ProviderKey
	Encrypted         string
	Priority          int
	Weight            int
	RPMLimit          int
	CooldownUntil     time.Time
	OwnerID           string
	AllowedModels     []string
	MonthlyTokenLimit *int64
	RevenueShareBP    int
}

type Store interface {
	ActiveKeys(ctx context.Context) ([]Record, error)
	ReportKeyFailure(ctx context.Context, id string, cooldownUntil time.Time, exhausted bool, lastError string) error
}

type entry struct {
	Record
	current int         // 平滑加权轮询的当前权重
	recent  []time.Time // 最近一分钟的使用时间
}

type Pool struct {
	store    Store
	master   []byte
	cooldown time.Duration
	now      func() time.Time

	mu   sync.Mutex
	keys map[string]*entry
	wg   sync.WaitGroup
}

func New(store Store, master []byte, cooldown time.Duration) *Pool {
	return &Pool{store: store, master: master, cooldown: cooldown, now: time.Now, keys: map[string]*entry{}}
}

// Refresh 从数据库重新加载。force=true 时以数据库的冷却状态为准（管理员手动恢复 Key）；
// 否则保留内存中更晚的冷却时间，避免异步回写尚未落库时被旧值覆盖。
func (p *Pool) Refresh(ctx context.Context, force bool) error {
	recs, err := p.store.ActiveKeys(ctx)
	if err != nil {
		return err
	}
	next := map[string]*entry{}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range recs {
		plain, err := crypto.Decrypt(p.master, r.Encrypted, r.ID)
		if err != nil {
			slog.Error("Key 解密失败，已跳过（主密钥是否变更？）", "key_id", r.ID, "label", r.Label)
			continue
		}
		r.APIKey, r.Encrypted = plain, ""
		e := &entry{Record: r}
		if old := p.keys[r.ID]; old != nil {
			e.current, e.recent = old.current, old.recent
			if !force && old.CooldownUntil.After(e.CooldownUntil) {
				e.CooldownUntil = old.CooldownUntil
			}
		}
		next[r.ID] = e
	}
	p.keys = next
	return nil
}

// Run 每 60 秒同步一次，直到 ctx 结束。
func (p *Pool) Run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := p.Refresh(ctx, false); err != nil && ctx.Err() == nil {
				slog.Warn("刷新 Key 池失败，继续使用内存中的数据", "err", err)
			}
		}
	}
}

// ErrNoKey 表示当前没有可用 Key；RetryAfter 为 0 表示根本没有配置。
type ErrNoKey struct{ RetryAfter time.Duration }

func (e *ErrNoKey) Error() string {
	return fmt.Sprintf("没有可用的 Key（%s 后重试）", e.RetryAfter)
}

func (p *Pool) Pick(provider, model string, exclude map[string]bool) (llm.ProviderKey, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	var group []*entry
	var wait time.Duration
	later := func(t time.Time) {
		if d := t.Sub(now); wait == 0 || d < wait {
			wait = d
		}
	}
	for _, e := range p.keys {
		if e.Provider != provider || exclude[e.ID] {
			continue
		}
		// 平台 Key 默认服务该厂商全部模型；贡献者 Key 必须显式映射模型。
		if len(e.AllowedModels) > 0 && !slices.Contains(e.AllowedModels, model) {
			continue
		}
		if e.OwnerID != "" && len(e.AllowedModels) == 0 {
			continue
		}
		if e.CooldownUntil.After(now) {
			later(e.CooldownUntil)
			continue
		}
		for len(e.recent) > 0 && now.Sub(e.recent[0]) >= time.Minute {
			e.recent = e.recent[1:]
		}
		if e.RPMLimit > 0 && len(e.recent) >= e.RPMLimit {
			later(e.recent[0].Add(time.Minute))
			continue
		}
		if len(group) > 0 && e.Priority > group[0].Priority {
			continue
		}
		if len(group) > 0 && e.Priority < group[0].Priority {
			group = group[:0]
		}
		group = append(group, e)
	}
	if len(group) == 0 {
		return llm.ProviderKey{}, &ErrNoKey{RetryAfter: wait}
	}
	total := 0
	var best *entry
	for _, e := range group {
		e.current += e.Weight
		total += e.Weight
		if best == nil || e.current > best.current || (e.current == best.current && e.ID < best.ID) {
			best = e
		}
	}
	best.current -= total
	if best.RPMLimit > 0 {
		best.recent = append(best.recent, now)
	}
	return best.ProviderKey, nil
}

// ReportFailure 按错误类型冷却 Key，并异步回写数据库。
func (p *Pool) ReportFailure(id string, err *llm.UpstreamError) {
	var d time.Duration
	exhausted := false
	switch err.Kind {
	case llm.ErrAuth:
		d = time.Hour
	case llm.ErrQuota:
		d, exhausted = 24*time.Hour, true // 状态改为 exhausted，需管理员恢复
	case llm.ErrRateLimit:
		d = p.cooldown
		if err.RetryAfter > 0 {
			d = min(err.RetryAfter, time.Hour)
		}
	case llm.ErrServer:
		d = 10 * time.Second // 多半是厂商整体故障，短暂避让即可
	default:
		return
	}
	until := p.now().Add(d)
	p.mu.Lock()
	if e := p.keys[id]; e != nil && until.After(e.CooldownUntil) {
		e.CooldownUntil = until
	}
	p.mu.Unlock()

	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if werr := p.store.ReportKeyFailure(ctx, id, until, exhausted, fmt.Sprintf("%s (HTTP %d)", err.Kind, err.Status)); werr != nil {
			slog.Error("回写 Key 状态失败", "key_id", id, "err", werr)
		}
	}()
}

// Wait 等待异步回写完成，用于优雅退出。
func (p *Pool) Wait() { p.wg.Wait() }

// AsNoKey 是 errors.As 的便捷封装。
func AsNoKey(err error) (*ErrNoKey, bool) {
	var e *ErrNoKey
	return e, errors.As(err, &e)
}
