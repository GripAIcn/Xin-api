package handler

import (
	"context"
	"testing"
	"time"

	"Xin-api/internal/model"
	"Xin-api/internal/service"
	"Xin-api/internal/store/postgresql"
)

type cancellationBillingRepo struct {
	postgresql.LogRepo
	writeCount int
	log        *model.RequestLog
	bill       *model.BillingRecord
	bounded    bool
}

func (r *cancellationBillingRepo) CreateWithBilling(ctx context.Context, log *model.RequestLog, bill *model.BillingRecord, _ *model.RequestPayload) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, r.bounded = ctx.Deadline()
	r.writeCount++
	r.log, r.bill = log, bill
	return nil
}

func TestSettleUsageAfterClientDisconnect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	repo := &cancellationBillingRepo{}
	h := &ChatHandler{logRepo: repo}
	res := &service.ForwardResult{StatusCode: 200, HasUsage: true, InputTokens: 10, OutputTokens: 8, IsStream: true, IsCancelled: true, CancelledBy: "client"}
	price := &model.PriceSnapshot{OutputPrice: model.MoneyFromFloat(1_000_000), Ratio: 1, Currency: model.CurrencyCNY}

	h.settleUsage(ctx, "req-test", "test", "", "chat", 1, 2, "", time.Now(), nil, &model.Channel{ID: 3}, nil, nil, &model.User{}, price, nil, res)

	if repo.writeCount != 1 || !repo.bounded {
		t.Fatalf("writeCount=%d bounded=%v", repo.writeCount, repo.bounded)
	}
	if !repo.log.IsCancelled || repo.log.CancelledBy == nil || *repo.log.CancelledBy != "client" {
		t.Fatalf("missing client cancellation: %+v", repo.log)
	}
	if repo.bill.OutputTokens != 8 || !repo.bill.SettleCost.Equal(model.MoneyFromFloat(8).Decimal) {
		t.Fatalf("incorrect partial usage or charge: %+v", repo.bill)
	}
}
