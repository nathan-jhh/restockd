package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/genguzzz/restockd/internal/domain"
	"github.com/genguzzz/restockd/internal/fetch"
	"github.com/genguzzz/restockd/internal/notify"
	"github.com/genguzzz/restockd/internal/payqr"
	"github.com/genguzzz/restockd/internal/provider"
	"github.com/genguzzz/restockd/internal/solver"
)

// 事件与通知的构造集中在这里：每个构造函数返回 (事件, 通知)，通知为 nil 表示只记事件不推送；
// recordEvent 是出口（持续同一轮询错误不重复记事件，只经 push 推送）。

const notifyTimeout = 30 * time.Second

// pollErrorNotifyAfter 连续失败满这么多次才推送一次轮询失败：偶发超时通常下一轮就恢复，不打扰。
const pollErrorNotifyAfter = 3

// recordEvent 写库、广播，并按类型异步发送通知（随引擎停止而取消，Stop 等待其退出）。
func (e *Engine) recordEvent(ctx context.Context, event domain.Event, message *notify.Message) {
	if err := e.store.AddEvent(ctx, &event); err != nil {
		e.log.Warn("save event", "err", err)
	}
	e.bus.Publish("event", event)
	if message == nil {
		return
	}
	message.Event = cmp.Or(message.Event, string(event.Type))
	e.push(*message)
}

// push 异步发送一条通知。
func (e *Engine) push(message notify.Message) {
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		notifyCtx, cancel := context.WithTimeout(e.rootCtx, notifyTimeout)
		defer cancel()
		for channel, err := range e.hub.Notify(notifyCtx, message) {
			if err != nil {
				e.log.Warn("notify failed", "channel", channel, "err", err)
			}
		}
	}()
}

// onChallenge 人工验证挂起：推送界面并通知用户去处理。
func (e *Engine) onChallenge(pending solver.Pending) {
	e.bus.Publish("challenge", pending)
	event, message := challengeNotice(pending, e.publicURL)
	e.recordEvent(e.rootCtx, event, message)
}

// TestNotify 向所有启用通道发送测试消息，返回各通道结果：ok / 错误信息 / disabled / not configured。
func (e *Engine) TestNotify(ctx context.Context) map[string]string {
	ctx, cancel := context.WithTimeout(ctx, notifyTimeout)
	defer cancel()
	results := e.hub.Channels() // 各通道 disabled / not_configured / ok，未就绪的通道不会发送
	for channel, err := range e.hub.Notify(ctx, notify.Message{Title: "restockd 测试通知", Body: "如果你看到这条消息，说明通知通道配置正确。"}) {
		results[channel] = "ok"
		if err != nil {
			results[channel] = err.Error()
		}
	}
	return results
}

// stockNotice 目录变化事件：只有被关注商品的补货 / 价格变动才推送；新品上架对所有商品推送。
func stockNotice(site domain.Site, event domain.Event, watched map[string]bool, products map[string]domain.Product) (domain.Event, *notify.Message) {
	switch event.Type {
	case domain.EventRestock, domain.EventPriceChange:
		if !watched[event.ProductID] {
			return event, nil
		}
	case domain.EventNewProduct:
	default:
		return event, nil
	}
	return event, &notify.Message{Title: "[" + site.Name + "] " + event.Title, Body: event.Detail, URL: products[event.ProductID].URL}
}

// pollErrorNotice 轮询失败；failures 为含本次的连续失败次数，恰好达到 pollErrorNotifyAfter 时推送一次，其余只记事件。
func pollErrorNotice(site domain.Site, err error, failures int) (domain.Event, *notify.Message) {
	detail := err.Error()
	if fetch.IsChallenge(err) {
		detail += "；请在站点设置中启用 FlareSolverr，或给监控账号粘贴同一 IP/UA 获取的 cf_clearance Cookie"
	}
	if errors.Is(err, provider.ErrSiteMaintenance) {
		detail += "；站点本身停机，恢复前会持续失败，无需处理"
	}
	event := domain.Event{Type: domain.EventPollError, SiteID: site.ID, Title: site.Name + " 轮询失败", Detail: detail}
	if failures != pollErrorNotifyAfter {
		return event, nil
	}
	event.Title = fmt.Sprintf("%s 轮询连续失败 %d 次", site.Name, failures)
	return event, &notify.Message{Event: string(event.Type), Title: event.Title, Body: "恢复前监控不到补货。\n" + detail, URL: site.BaseURL}
}

// pollRecoveredNotice 之前失败的站点轮询恢复；推送过失败的才推送恢复，随「轮询失败」一起订阅。
func pollRecoveredNotice(site domain.Site) (domain.Event, *notify.Message) {
	event := domain.Event{Type: domain.EventPollRecovered, SiteID: site.ID, Title: site.Name + " 轮询恢复", Detail: "上次错误：" + site.LastError}
	if site.ConsecutiveFail < pollErrorNotifyAfter {
		return event, nil
	}
	return event, &notify.Message{Event: string(domain.EventPollError), Title: event.Title, Body: fmt.Sprintf("此前连续失败 %d 次。\n%s", site.ConsecutiveFail, event.Detail), URL: site.BaseURL}
}

// orderNotice 锁单结果；试下单无论成败都只记事件不推送。
func orderNotice(site domain.Site, order domain.Order) (domain.Event, *notify.Message) {
	kind := "锁单"
	if order.Spec.DryRun {
		kind = "试下单"
	}
	event := domain.Event{Type: domain.EventOrder, SiteID: site.ID, ProductID: order.ProductID}
	switch order.Status {
	case domain.OrderFailed:
		event.Title = fmt.Sprintf("%s %s失败: %s", site.Name, kind, order.ProductName)
		event.Detail = order.Error
	case domain.OrderDryRun:
		event.Title = fmt.Sprintf("%s 试下单通过: %s", site.Name, order.ProductName)
		event.Detail = order.Result.Message
	default:
		event.Title = fmt.Sprintf("%s 锁单成功: %s", site.Name, order.ProductName)
		event.Detail = order.Result.PayURL
	}
	if order.Spec.DryRun {
		return event, nil
	}
	body := orderErrorText(order.Error)
	var qrs []notify.QRCode
	if order.Status != domain.OrderFailed {
		todo := "请尽快支付"
		if order.Result.Paid {
			todo = "账单已付清，无需再付款"
		}
		body = fmt.Sprintf("周期 %s · 数量 %d · 优惠码 %s\n应付 %s\n订单 %s · 账单 %s，%s", order.Spec.Cycle, order.Spec.Qty, cmp.Or(order.Spec.Coupon, "无"), order.Result.Total,
			cmp.Or(order.Result.OrderID, "-"), cmp.Or(order.Result.InvoiceID, "-"), todo)
		qrs = renderNotifyQRs(site, order)
	}
	return event, &notify.Message{Title: event.Title, Body: body, URL: order.Result.PayURL, QRs: qrs}
}

// orderErrorText 锁单失败的推送正文：验证码没通过时先用中文说清结果，原始错误附在后面供排查。
// 站点只在验证码通过后才生成账单，所以这类失败不会留下待付账单。
func orderErrorText(raw string) string {
	if !strings.Contains(raw, "solve "+string(solver.KindTurnstile)+": ") && !strings.Contains(raw, "solve "+string(solver.KindImage)+": ") {
		return raw
	}
	summary := "验证码没有通过"
	if _, manual, ok := strings.Cut(raw, "manual: "); ok {
		switch {
		case strings.Contains(manual, solver.ErrChallengeCancelled.Error()):
			summary = "自动验证没有通过，等待处理时被取消"
		case strings.Contains(manual, context.DeadlineExceeded.Error()):
			summary = "自动验证没有通过，等待时间已过"
		}
	}
	return summary + "，这一单没有生成账单。\n原始错误：" + raw
}

func renderNotifyQRs(site domain.Site, order domain.Order) []notify.QRCode {
	if order.Result.Paid {
		return nil
	}
	items := order.Result.PayQRs
	if len(items) == 0 && order.Result.PayURL != "" {
		items = payqr.FallbackFromPayURL(order.Result.PayURL, site.BaseURL, order.Spec.Gateway)
	}
	out := make([]notify.QRCode, 0, len(items))
	for _, qr := range items {
		png, err := payqr.EncodePNG(qr.Content, payqr.DefaultPNGSize)
		if err != nil {
			continue
		}
		out = append(out, notify.QRCode{
			Kind:     qr.Kind,
			Label:    qr.Label,
			Content:  qr.Content,
			DeepLink: qr.DeepLink,
			Note:     qr.Note,
			Native:   qr.Native,
			PNG:      png,
		})
	}
	return out
}

// sessionExpiredNotice 会话失效且无法自动恢复。
func sessionExpiredNotice(account domain.Account) (domain.Event, *notify.Message) {
	title := "账号会话失效: " + account.Label
	return domain.Event{Type: domain.EventAccount, SiteID: account.SiteID, Title: title, Detail: "请重新粘贴 Cookie，或给账号设置用户名密码以自动登录"},
		&notify.Message{Title: title, Body: "站点 " + account.SiteID + " 需要重新粘贴 Cookie，或设置用户名密码自动登录"}
}

// loginFailedNotice 自动登录失败；站点拒绝密码时说明已暂停自动登录。
func loginFailedNotice(account domain.Account, err error) (domain.Event, *notify.Message) {
	title := "账号自动登录失败: " + account.Label
	body := "站点 " + account.SiteID + "：" + err.Error()
	if errors.Is(err, provider.ErrLoginFailed) {
		body += "\n站点拒绝了当前密码，已暂停自动登录；修改密码或手动点「登录」后恢复"
	}
	return domain.Event{Type: domain.EventAccount, SiteID: account.SiteID, Title: title, Detail: err.Error()}, &notify.Message{Title: title, Body: body}
}

// challengeNotice 自动验证没通过。图片验证码照图输入字符即可，链接指向收件箱（配置了 PublicURL 时）；
// 其余类型要从开发者工具取 token，对多数人不现实，直接建议去官网操作，链接指向站点首页。
func challengeNotice(pending solver.Pending, publicURL string) (domain.Event, *notify.Message) {
	link := ""
	if publicURL != "" {
		link = publicURL + "/challenges"
	}
	challenge := pending.Challenge
	expires := pending.ExpiresAt.Local().Format("15:04:05")
	title, body := "需要输入图片验证码", fmt.Sprintf("%s\n自动识别没有成功，请在 %s 前打开页面照图输入字符", challenge.Purpose, expires)
	if challenge.Kind != solver.KindImage {
		title = "自动验证没有通过"
		body = fmt.Sprintf("%s\n这次操作没有完成，你可以不处理，%s 会自动结束。急用的话请到官网自己操作", challenge.Purpose, expires)
		if home := siteHome(challenge.PageURL); home != "" {
			link = home
		}
	}
	return domain.Event{Type: domain.EventChallenge, SiteID: challenge.SiteID, Title: "需要人工验证: " + challenge.Purpose, Detail: fmt.Sprintf("%s，%s 前处理", challenge.Kind, pending.ExpiresAt.Local().Format("15:04:05"))},
		&notify.Message{Title: title, Body: body, URL: link}
}

// siteHome 取页面地址的站点首页；不是完整的 http(s) 地址时返回空串。
func siteHome(pageURL string) string {
	u, err := url.Parse(pageURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host + "/"
}
