package keypool

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/Babanmei/magpie/ai-gateway/internal/crypto"
	"github.com/Babanmei/magpie/ai-gateway/internal/llm"
)

type fakeStore struct{ recs []Record }

func (f *fakeStore) ActiveKeys(context.Context) ([]Record, error) {
	return append([]Record(nil), f.recs...), nil
}
func (f *fakeStore) ReportKeyFailure(context.Context, string, time.Time, bool, string) error {
	return nil
}

func setup(t *testing.T, recs ...Record) (*Pool, *time.Time) {
	t.Helper()
	master := bytes.Repeat([]byte{1}, 32)
	for i := range recs {
		recs[i].Provider = "openai"
		recs[i].Encrypted, _ = crypto.Encrypt(master, "sk-"+recs[i].ID, recs[i].ID)
	}
	p := New(&fakeStore{recs}, master, time.Minute)
	now := time.Unix(1_700_000_000, 0)
	p.now = func() time.Time { return now }
	if err := p.Refresh(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	return p, &now
}

func rec(id string, prio, weight, rpm int) Record {
	return Record{ProviderKey: llm.ProviderKey{ID: id}, Priority: prio, Weight: weight, RPMLimit: rpm}
}

func TestWeightAndPriority(t *testing.T) {
	p, _ := setup(t, rec("a", 1, 3, 0), rec("b", 1, 1, 0), rec("c", 2, 100, 0))
	got := map[string]int{}
	for range 40 {
		k, err := p.Pick("openai", "test-model", nil)
		if err != nil || k.APIKey != "sk-"+k.ID {
			t.Fatal(k, err)
		}
		got[k.ID]++
	}
	if got["a"] != 30 || got["b"] != 10 {
		t.Fatalf("权重分布不符: %v", got)
	}
	if k, _ := p.Pick("openai", "test-model", map[string]bool{"a": true, "b": true}); k.ID != "c" {
		t.Fatalf("应降级到低优先级 Key，得到 %q", k.ID)
	}
}

func TestCooldown(t *testing.T) {
	p, now := setup(t, rec("a", 1, 1, 0))
	p.ReportFailure("a", &llm.UpstreamError{Kind: llm.ErrRateLimit, RetryAfter: 5 * time.Second})
	_, err := p.Pick("openai", "test-model", nil)
	if e, ok := AsNoKey(err); !ok || e.RetryAfter != 5*time.Second {
		t.Fatalf("应遵守 Retry-After: %v", err)
	}
	p.Refresh(context.Background(), false)
	if _, err := p.Pick("openai", "test-model", nil); err == nil {
		t.Fatal("定时刷新不应清掉内存中的冷却")
	}
	*now = now.Add(6 * time.Second)
	if _, err := p.Pick("openai", "test-model", nil); err != nil {
		t.Fatal(err)
	}
	p.ReportFailure("a", &llm.UpstreamError{Kind: llm.ErrRequest})
	if _, err := p.Pick("openai", "test-model", nil); err != nil {
		t.Fatal("请求类错误不应冷却 Key")
	}
	p.ReportFailure("a", &llm.UpstreamError{Kind: llm.ErrAuth})
	p.Refresh(context.Background(), true)
	if _, err := p.Pick("openai", "test-model", nil); err != nil {
		t.Fatal("强制刷新应以数据库为准")
	}
}

func TestRPM(t *testing.T) {
	p, now := setup(t, rec("a", 1, 1, 2))
	for range 2 {
		if _, err := p.Pick("openai", "test-model", nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.Pick("openai", "test-model", nil); err == nil {
		t.Fatal("应触发 RPM 限制")
	}
	*now = now.Add(time.Minute)
	if _, err := p.Pick("openai", "test-model", nil); err != nil {
		t.Fatal(err)
	}
}
