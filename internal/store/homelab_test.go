package store

import (
	"context"
	"testing"
	"time"

	"github.com/genguzzz/restockd/internal/domain"
)

func TestReplaceProductsDiffAndCheckpoint(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	p1 := domain.Product{ID: "1", Name: "A", Stock: domain.Stock{Status: domain.StockIn}}
	p2 := domain.Product{ID: "2", Name: "B", Stock: domain.Stock{Status: domain.StockOut}}
	if err := st.ReplaceProducts(ctx, "s1", []domain.Product{p1, p2}); err != nil {
		t.Fatal(err)
	}
	// 移除 p2，保留不变的 p1，新增 p3。
	p3 := domain.Product{ID: "3", Name: "C", Stock: domain.Stock{Status: domain.StockIn}}
	if err := st.ReplaceProducts(ctx, "s1", []domain.Product{p1, p3}); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListProducts(ctx, "s1")
	if err != nil || len(list) != 2 || list[0].ID != "1" || list[1].ID != "3" {
		t.Fatalf("unexpected products after diff replace: %v %+v", err, list)
	}
	if err := st.Checkpoint(ctx); err != nil {
		t.Fatalf("checkpoint failed: %v", err)
	}
}

func TestTrackStockLastSeenThrottle(t *testing.T) {
	st := openTest(t)
	st.SetLastSeenThrottle(10 * time.Minute)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	if _, err := st.TrackStock(ctx, "s", []domain.Product{stocked("a", domain.StockIn)}, nil, t0); err != nil {
		t.Fatal(err)
	}
	// 3 分钟后（未到 10 分钟阈值）不刷新 last_seen_at。
	if _, err := st.TrackStock(ctx, "s", []domain.Product{stocked("a", domain.StockIn)}, nil, t0.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	wins, err := st.StockWindows(ctx, "s", "a", 1)
	if err != nil || len(wins) != 1 || !wins[0].LastSeenAt.Equal(t0) {
		t.Fatalf("expected throttled last_seen_at=%v, got %v %+v", t0, err, wins)
	}
	// 12 分钟后应刷新 last_seen_at。
	if _, err := st.TrackStock(ctx, "s", []domain.Product{stocked("a", domain.StockIn)}, nil, t0.Add(12*time.Minute)); err != nil {
		t.Fatal(err)
	}
	wins, err = st.StockWindows(ctx, "s", "a", 1)
	if err != nil || len(wins) != 1 || !wins[0].LastSeenAt.Equal(t0.Add(12*time.Minute)) {
		t.Fatalf("expected updated last_seen_at=%v, got %v %+v", t0.Add(12*time.Minute), err, wins)
	}
}
