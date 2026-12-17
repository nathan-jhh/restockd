package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/genguzzz/restockd/internal/domain"
	"github.com/genguzzz/restockd/internal/payqr"
	"github.com/genguzzz/restockd/internal/provider"
)

const payQRResolveTimeout = 25 * time.Second

// orderOpLockKey 订单级互斥锁键：CancelOrder、RefreshOrderPayQRs 与锁单后 enrichOrderPayQRs 写库共用，
// 防止已取消订单被后台提码复活，或用户手动切换的新二维码被旧提码覆盖。
func orderOpLockKey(orderID string) string { return "order:" + orderID }

// enrichOrderPayQRs 在锁单成功后尽力从站点账单页/收银台提取原生支付二维码（带独立超时）。
// 返回值：updated 表示是否写入了更新后的二维码/账单号；cancelled 表示提码期间订单已被用户取消。
func (e *Engine) enrichOrderPayQRs(ctx context.Context, site domain.Site, order *domain.Order) (updated bool, cancelled bool) {
	if order.Status != domain.OrderPlaced {
		return false, false
	}
	fallback := payqr.FallbackFromPayURL(order.Result.PayURL, site.BaseURL, order.Spec.Gateway)
	if len(order.Result.PayQRs) == 0 && len(fallback) > 0 {
		order.Result.PayQRs = fallback
	}
	if order.AccountID == "" {
		return false, false
	}
	resolveCtx, cancel := context.WithTimeout(ctx, payQRResolveTimeout)
	defer cancel()

	// 自动提码传空 gateway，让策略 A 自动优先提取支付宝/微信原生扫码串（不被默认下单网关如 stripe_next 锁死）。
	res, err := e.resolveOrderPayQRs(resolveCtx, site, *order, "")
	if err != nil {
		if !errors.Is(err, provider.ErrNotSupported) {
			e.log.Warn("resolve order pay qr failed, keeping fallback",
				"order", order.ID,
				"site", site.ID,
				"invoice", order.Result.InvoiceID,
				"err", err,
			)
		}
		return false, false
	}
	if len(res.QRs) == 0 && res.InvoiceID == "" {
		return false, false
	}

	// 写回前加订单级互斥锁并回读最新状态，防止覆盖并发的取消订单或手动切换二维码
	lock := e.orderLocks.Get(orderOpLockKey(order.ID))
	lock.Lock()
	defer lock.Unlock()

	readCtx, readCancel := context.WithTimeout(context.WithoutCancel(e.rootCtx), 5*time.Second)
	defer readCancel()
	latest, getErr := e.store.GetOrder(readCtx, order.ID)
	if getErr == nil {
		if latest.Status != domain.OrderPlaced {
			*order = latest
			return false, true
		}
		// 若用户已提前手动刷新得到了原生二维码，不覆盖用户的新码
		if hasNewerManualQRs(latest.Result.PayQRs, order.Result.PayQRs) {
			*order = latest
			return false, false
		}
		*order = latest
	}
	if res.InvoiceID != "" && order.Result.InvoiceID == "" {
		order.Result.InvoiceID = res.InvoiceID
		updated = true
	}
	if len(res.QRs) > 0 {
		order.Result.PayQRs = res.QRs
		updated = true
	}
	return updated, false
}

func hasNewerManualQRs(latest, initial []domain.PayQR) bool {
	if len(latest) == 0 {
		return false
	}
	// 初始仅含兜底码，若 DB 中已经变为原生码说明用户在提码期间已手动刷新成功
	latestNative := false
	for _, q := range latest {
		if q.Native {
			latestNative = true
			break
		}
	}
	initialNative := false
	for _, q := range initial {
		if q.Native {
			initialNative = true
			break
		}
	}
	return latestNative && !initialNative
}

// RefreshOrderPayQRs 手动刷新或按指定支付方式（如 antom_alipay_cn / qianjimiao.wechat / qianjimiao.alipay）重新提取订单支付二维码。
func (e *Engine) RefreshOrderPayQRs(ctx context.Context, orderID, gateway string) (domain.Order, error) {
	lock := e.orderLocks.Get(orderOpLockKey(orderID))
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

	var res provider.PayQRResolution
	if order.AccountID != "" {
		resolveCtx, cancel := context.WithTimeout(ctx, e.interactiveTimeout())
		defer cancel()
		res, err = e.resolveOrderPayQRs(resolveCtx, site, order, gateway)
		if err != nil && !errors.Is(err, provider.ErrNotSupported) {
			return order, err
		}
	}

	if res.InvoiceID != "" && order.Result.InvoiceID == "" {
		order.Result.InvoiceID = res.InvoiceID
	}
	switch {
	case len(res.QRs) > 0:
		order.Result.PayQRs = res.QRs
	case len(order.Result.PayQRs) == 0:
		// 仅在订单原本没有二维码时才写兜底码，绝不覆盖已有原生扫码串
		order.Result.PayQRs = payqr.FallbackFromPayURL(order.Result.PayURL, site.BaseURL, gateway)
	}
	if len(order.Result.PayQRs) == 0 {
		return order, invalidf("order %s has no payment url or qr code available", order.ID)
	}

	saveCtx, saveCancel := context.WithTimeout(context.WithoutCancel(e.rootCtx), 10*time.Second)
	defer saveCancel()
	if err := e.store.SaveOrder(saveCtx, order); err != nil {
		return order, err
	}
	e.bus.Publish("order", order)
	return order, nil
}

func (e *Engine) resolveOrderPayQRs(ctx context.Context, site domain.Site, order domain.Order, gateway string) (provider.PayQRResolution, error) {
	c, err := e.prepare(ctx, site, order.AccountID)
	if err != nil {
		return provider.PayQRResolution{}, err
	}
	resolver, ok := c.inst.(provider.PayQRResolver)
	if !ok {
		return provider.PayQRResolution{}, provider.ErrNotSupported
	}
	var res provider.PayQRResolution
	req := provider.PayQRRequest{Result: order.Result, Gateway: gateway}
	err = e.run(ctx, c, true, func() error {
		var resolveErr error
		res, resolveErr = resolver.ResolvePayQRs(ctx, c.env, req)
		return resolveErr
	})
	if err != nil {
		return provider.PayQRResolution{}, fmt.Errorf("resolve pay qr: %w", err)
	}
	res.QRs = payqr.Normalize(res.QRs)
	return res, nil
}
