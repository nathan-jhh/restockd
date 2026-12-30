package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/genguzzz/restockd/internal/domain"
	"github.com/genguzzz/restockd/internal/notify"
	"github.com/genguzzz/restockd/internal/provider"
)

type chanNotifier chan notify.Message

func (c chanNotifier) Name() string { return "test" }

func (c chanNotifier) Send(_ context.Context, message notify.Message) error {
	c <- message
	return nil
}

// 同一错误持续失败：只在第 3 次推送一次，恢复时再推送一次；只订阅 poll_error 即可收到两条。
func TestPollErrorNotifiesOncePerOutage(t *testing.T) {
	e, _ := newSettingsEngine(t)
	sent := make(chanNotifier, 16)
	e.hub.SetNotifiers([]notify.Notifier{sent}, []string{string(domain.EventPollError)})
	site := domain.Site{ID: "s", Name: "DMIT", BaseURL: "https://example.com"}
	pollErr := errors.New("403 Access Restricted")
	for i := range 6 {
		site.ConsecutiveFail = i
		e.reportPollError(context.Background(), site, pollErr)
		site.LastError = pollErr.Error()
	}
	receive := func() notify.Message {
		t.Helper()
		select {
		case m := <-sent:
			return m
		case <-time.After(5 * time.Second):
			t.Fatal("no notification")
			return notify.Message{}
		}
	}
	if m := receive(); !strings.Contains(m.Title, "连续失败 3 次") || !strings.Contains(m.Body, "Access Restricted") {
		t.Fatalf("unexpected message: %+v", m)
	}
	site.ConsecutiveFail = 6
	event, message := pollRecoveredNotice(site)
	e.recordEvent(context.Background(), event, message)
	if m := receive(); !strings.Contains(m.Title, "轮询恢复") {
		t.Fatalf("unexpected message: %+v", m)
	}
	e.Stop() // 等在途通知全部结束
	if len(sent) != 0 {
		t.Fatalf("%d extra notifications", len(sent))
	}
}

// 偶发失败（不到 3 次就恢复）：失败与恢复都不推送。
func TestTransientPollErrorStaysQuiet(t *testing.T) {
	site := domain.Site{ID: "s", Name: "DMIT", ConsecutiveFail: 1, LastError: "timeout"}
	if _, message := pollErrorNotice(site, errors.New("timeout"), 2); message != nil {
		t.Fatal("transient failure should not notify")
	}
	if _, message := pollRecoveredNotice(site); message != nil {
		t.Fatal("recovery of a transient failure should not notify")
	}
}

func init() {
	provider.Register(provider.Meta{Kind: "slow", Name: "slow", MinInterval: time.Minute, DefaultInterval: time.Minute, Caps: provider.Capabilities{Catalog: true}}, func(domain.Site) (provider.Provider, error) {
		return blockingCatalogProvider{}, nil
	})
}

type blockingCatalogProvider struct {
	provider.Provider
}

func (b blockingCatalogProvider) Meta() provider.Meta {
	return provider.Meta{Kind: "slow", Name: "slow", MinInterval: time.Minute, DefaultInterval: time.Minute, Caps: provider.Capabilities{Catalog: true}}
}

func (b blockingCatalogProvider) Catalog(ctx context.Context, _ provider.Env) (domain.Catalog, error) {
	<-ctx.Done()
	return domain.Catalog{}, ctx.Err()
}

// 单轮 pollTimeout 超时后，markPollResult 与 reportPollError 仍应使用独立短超时上下文成功落库。
func TestPollSiteTimeoutStillRecordsErrorEvent(t *testing.T) {
	e, st := newSettingsEngine(t)
	origTimeout := pollTimeout
	pollTimeout = 40 * time.Millisecond
	t.Cleanup(func() { pollTimeout = origTimeout })

	site := domain.Site{ID: "dmit-timeout", Kind: "slow", Name: "DMIT", BaseURL: "https://www.dmit.io", Enabled: true}
	if err := st.SaveSite(context.Background(), site); err != nil {
		t.Fatal(err)
	}
	runner := &siteRunner{site: site, provider: blockingCatalogProvider{}}

	_, err := e.pollSite(context.Background(), runner)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want context.DeadlineExceeded, got %v", err)
	}

	gotSite, err := st.GetSite(context.Background(), site.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotSite.LastError, "context deadline exceeded") {
		t.Fatalf("expected site.LastError persisted after pollTimeout, got %q", gotSite.LastError)
	}

	events, err := st.ListEvents(context.Background(), site.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 || events[0].Type != domain.EventPollError {
		t.Fatalf("expected poll_error event persisted after pollTimeout, got %+v", events)
	}

	// 若是父上下文取消（停机/重载站点），不应写入伪造的轮询失败事件。
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	site2 := domain.Site{ID: "dmit-cancel", Kind: "slow", Name: "DMIT", BaseURL: "https://www.dmit.io", Enabled: true}
	if err := st.SaveSite(context.Background(), site2); err != nil {
		t.Fatal(err)
	}
	_, _ = e.pollSite(canceledCtx, &siteRunner{site: site2, provider: blockingCatalogProvider{}})
	gotSite2, err := st.GetSite(context.Background(), site2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotSite2.LastError != "" {
		t.Fatalf("parent cancel must not record LastError, got %q", gotSite2.LastError)
	}
}
