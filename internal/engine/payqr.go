package engine

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/genguzzz/restockd/internal/domain"
	"github.com/genguzzz/restockd/internal/payqr"
	"github.com/genguzzz/restockd/internal/provider"
)

const payQRResolveTimeout = 25 * time.Second

func payQRLockKey(orderID string) string { return "payqr:" + orderID }

// enrichOrderPayQRs 在锁单成功后尽力从站点账单页/收银台提取原生支付二维码（带独立超时）。
// 任何提取失败都不影响订单状态，自动保留 PayURL 兜底二维码。
func (e *Engine) enrichOrderPayQRs(ctx context.Context, site domain.Site, order *domain.Order) bool {
	if order.Status != domain.OrderPlaced {
		return false
	}
	fallback := payqr.FallbackFromPayURL(order.Result.PayURL, site.BaseURL, order.Spec.Gateway)
	if len(order.Result.PayQRs) == 0 && len(fallback) > 0 {
		order.Result.PayQRs = fallback
	}
	if order.AccountID == "" {
		return false
	}
	resolveCtx, cancel := context.WithTimeout(ctx, payQRResolveTimeout)
	defer cancel()

	qrs, err := e.resolveOrderPayQRs(resolveCtx, site, *order, order.Spec.Gateway)
	if err != nil {
		e.log.Warn("resolve order pay qr failed, keeping fallback",
			"order", order.ID,
			"site", site.ID,
			"invoice", order.Result.InvoiceID,
			"err", err,
		)
		return false
	}
	if len(qrs) == 0 {
		return false
	}
	order.Result.PayQRs = qrs
	return true
}

// RefreshOrderPayQRs 手动刷新或按指定支付方式（如 antom_alipay_cn / qianjimiao.wechat / qianjimiao.alipay）重新提取订单支付二维码。
func (e *Engine) RefreshOrderPayQRs(ctx context.Context, orderID, gateway string) (domain.Order, error) {
	lock := e.orderLocks.Get(payQRLockKey(orderID))
	if !lock.TryLock() {
		return domain.Order{}, ErrOrderInFlight
	}
	defer lock.Unlock()

	order, err := e.store.GetOrder(ctx, orderID)
	if err != nil {
		return domain.Order{}, err
	}
	if order.Status != domain.OrderPlaced {
		return order, invalidf("only placed orders can refresh payment QR codes (status %s)", order.Status)
	}
	site, err := e.store.GetSite(ctx, order.SiteID)
	if err != nil {
		return order, err
	}
	gateway = strings.TrimSpace(gateway)

	var qrs []domain.PayQR
	if order.AccountID != "" {
		resolveCtx, cancel := context.WithTimeout(ctx, e.interactiveTimeout())
		defer cancel()
		qrs, err = e.resolveOrderPayQRs(resolveCtx, site, order, gateway)
		if err != nil {
			// 若站点明确不支持 PayQRResolver，回落 PayURL 兜底码而不报错
			if err != provider.ErrNotSupported {
				return order, err
			}
		}
	}
	if len(qrs) == 0 {
		qrs = payqr.FallbackFromPayURL(order.Result.PayURL, site.BaseURL, gateway)
	}
	if len(qrs) == 0 {
		return order, invalidf("order %s has no payment url or qr code available", order.ID)
	}
	order.Result.PayQRs = qrs
	if err := e.store.SaveOrder(ctx, order); err != nil {
		return order, err
	}
	e.bus.Publish("order", order)
	return order, nil
}

func (e *Engine) resolveOrderPayQRs(ctx context.Context, site domain.Site, order domain.Order, gateway string) ([]domain.PayQR, error) {
	c, err := e.prepare(ctx, site, order.AccountID)
	if err != nil {
		return nil, err
	}
	resolver, ok := c.inst.(provider.PayQRResolver)
	if !ok {
		return nil, provider.ErrNotSupported
	}
	var qrs []domain.PayQR
	req := provider.PayQRRequest{Result: order.Result, Gateway: gateway}
	err = e.run(ctx, c, true, func() error {
		var resolveErr error
		qrs, resolveErr = resolver.ResolvePayQRs(ctx, c.env, req)
		return resolveErr
	})
	if err != nil {
		return nil, fmt.Errorf("resolve pay qr: %w", err)
	}
	return payqr.Normalize(qrs), nil
}
