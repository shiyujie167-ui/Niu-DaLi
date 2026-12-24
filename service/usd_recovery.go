package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"

	"github.com/bytedance/gopkg/util/gopool"
)

const (
	usdRetryDelay    = 250 * time.Millisecond
	usdRetryMaxDelay = time.Minute
	// A request must be over, and its own retries must have ended, before
	// another process may close its hold.
	usdRetryLimit    = 12 * time.Hour
	usdHoldExpiry    = 24 * time.Hour
	usdSweepInterval = time.Hour
	// Reaches holds left behind while no process was running.
	usdSweepLookback = 7 * 24 * time.Hour
)

var (
	usdRetries    atomic.Int64
	usdDraining   = make(chan struct{})
	usdDrainOnce  sync.Once
	usdSweepStart sync.Once
)

// usdAnswered reports whether the journal decided on an operation. Any other
// error leaves open whether it was recorded.
func usdAnswered(err error) bool {
	return err == nil || errors.Is(err, model.ErrUSDConflict) || errors.Is(err, model.ErrUSDInvalid) || errors.Is(err, model.ErrUSDInsufficient)
}

// retryUSD repeats a terminal journal entry until the database answers, then
// calls done if it is recorded. The journal accepts one terminal entry per
// request and replays it, so an entry whose confirmation was lost is safe to
// repeat.
func retryUSD(userID int, requestID string, post func() error, done func()) {
	usdRetries.Add(1)
	gopool.Go(func() {
		defer usdRetries.Add(-1)
		deadline := time.Now().Add(usdRetryLimit)
		delay := usdRetryDelay
		for {
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-usdDraining:
				timer.Stop()
				time.Sleep(usdRetryDelay)
			}
			err := post()
			if err == nil {
				if done != nil {
					done()
				}
				common.SysLog(common.LogText("closed USD hold after a failed write (userId=%d, requestId=%s)", userID, requestID))
				return
			}
			if usdAnswered(err) && done == nil {
				return // The unconfirmed hold was never recorded.
			}
			if usdAnswered(err) || time.Now().After(deadline) {
				common.SysError(common.LogText("gave up closing USD hold (userId=%d, requestId=%s): %s", userID, requestID, err.Error()))
				return
			}
			delay = min(delay*2, usdRetryMaxDelay)
		}
	})
}

// DrainUSDRetries gives outstanding entries a last chance before the process
// exits. Whatever remains is closed by the hold recovery of a later process.
func DrainUSDRetries(ctx context.Context) {
	usdDrainOnce.Do(func() { close(usdDraining) })
	for usdRetries.Load() > 0 {
		select {
		case <-ctx.Done():
			common.SysError(common.LogText("exiting with %d USD holds not closed", usdRetries.Load()))
			return
		case <-time.After(usdRetryDelay / 5):
		}
	}
}

// StartUSDHoldRecovery closes holds whose process exited before it could
// settle or refund them. Nothing else would ever release that money. It also
// continues reprices that such a process left unfinished.
func StartUSDHoldRecovery() {
	usdSweepStart.Do(func() {
		if !common.IsMasterNode {
			return
		}
		gopool.Go(func() {
			since := time.Now().Add(-usdSweepLookback).Unix()
			for {
				resumeUSDReprices()
				before := time.Now().Add(-usdHoldExpiry).Unix()
				err := refundWithRetry(func() error { return closeExpiredUSDHolds(since, before) })
				if err == nil {
					since = before
				} else {
					common.SysError(common.LogText("USD hold recovery failed: %s", err.Error()))
				}
				if usdAnswered(err) {
					time.Sleep(usdSweepInterval)
				} else {
					time.Sleep(usdRetryMaxDelay)
				}
			}
		})
	})
}

// closeExpiredUSDHolds charges what the usage log recorded for a delivered
// answer and refunds a hold without one.
func closeExpiredUSDHolds(since, before int64) error {
	holds, err := model.ExpiredUSDHolds(since, before)
	if err != nil {
		return err
	}
	var failed error
	for _, hold := range holds {
		var closed bool
		charge, charged, err := model.USDLoggedCharge(hold.UserID, hold.Reference)
		if err == nil {
			closed, err = model.CloseUSDHold(hold, charge, charged)
		}
		if err != nil {
			failed = fmt.Errorf("userId=%d, requestId=%s: %w", hold.UserID, hold.Reference, err)
			continue
		}
		if !closed {
			continue
		}
		common.SysLog(common.LogText("closed expired USD hold (userId=%d, requestId=%s, held=%d, charged=%d)", hold.UserID, hold.Reference, hold.Amount, charge))
		if hold.TokenID <= 0 || charge == hold.Amount {
			continue
		}
		token, err := model.GetTokenByIds(hold.TokenID, hold.UserID)
		if err == nil && charge < hold.Amount {
			err = model.IncreaseTokenQuota(token.Id, token.Key, int(hold.Amount-charge))
		} else if err == nil {
			err = model.DecreaseTokenQuota(token.Id, token.Key, int(charge-hold.Amount))
		}
		if err != nil {
			// The account is settled; a deleted token has no budget to correct.
			common.SysLog(common.LogText("error adjusting token quota after funding settled (userId=%d, tokenId=%d, delta=%d): %s", hold.UserID, hold.TokenID, charge-hold.Amount, err.Error()))
		}
	}
	return failed
}

// RunUSDReprice rewrites the charges of a started reprice in the background.
// What it leaves behind is continued by StartUSDHoldRecovery.
func RunUSDReprice(id int) {
	gopool.Go(func() {
		delay := usdRetryDelay
		for {
			finished, err := model.ContinueUSDReprice(id)
			switch {
			case finished && err == nil:
				common.SysLog(common.LogText("finished USD reprice %d", id))
				return
			case err == nil:
				delay = usdRetryDelay
			case errors.Is(err, model.ErrUSDConflict) || delay > usdRetryMaxDelay:
				common.SysError(common.LogText("USD reprice %d stopped: %s", id, err.Error()))
				return
			default:
				time.Sleep(delay)
				delay *= 2
			}
		}
	})
}

func resumeUSDReprices() {
	ids, err := model.UnfinishedUSDReprices()
	if err != nil {
		common.SysError(common.LogText("failed to look for unfinished USD reprices: %s", err.Error()))
	}
	for _, id := range ids {
		RunUSDReprice(id)
	}
}
