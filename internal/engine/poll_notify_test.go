package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/genguzzz/restockd/internal/domain"
	"github.com/genguzzz/restockd/internal/notify"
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
