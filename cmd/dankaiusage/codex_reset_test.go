package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeCodexResetClient struct {
	mu          sync.Mutex
	reads       []codexRateLimitsResult
	readErrs    []error
	readCount   int
	readHook    func(int)
	consume     func(string, string) (string, error)
	consumeCall int
}

func (client *fakeCodexResetClient) ReadRateLimits() (codexRateLimitsResult, error) {
	client.mu.Lock()
	index := client.readCount
	client.readCount++
	hook := client.readHook
	if index < len(client.readErrs) && client.readErrs[index] != nil {
		err := client.readErrs[index]
		client.mu.Unlock()
		if hook != nil {
			hook(index)
		}
		return codexRateLimitsResult{}, err
	}
	if len(client.reads) == 0 {
		client.mu.Unlock()
		if hook != nil {
			hook(index)
		}
		return codexRateLimitsResult{}, nil
	}
	if index >= len(client.reads) {
		index = len(client.reads) - 1
	}
	result := client.reads[index]
	client.mu.Unlock()
	if hook != nil {
		hook(index)
	}
	return result, nil
}

func (client *fakeCodexResetClient) ConsumeReset(creditID, key string) (string, error) {
	client.mu.Lock()
	client.consumeCall++
	consume := client.consume
	client.mu.Unlock()
	if consume == nil {
		return "reset", nil
	}
	return consume(creditID, key)
}

func (*fakeCodexResetClient) Close() {}

func TestSelectCodexResetCreditUsesEarliestEligibleExpiry(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	credits := codexRateLimitResetCredits{AvailableCount: 5, Credits: []codexRateLimitResetCredit{
		{ID: "later", ResetType: "codexRateLimits", Status: "available", ExpiresAt: now.Add(2 * time.Hour).Unix()},
		{ID: "spark", ResetType: "sparkRateLimits", Status: "available", ExpiresAt: now.Add(time.Minute).Unix()},
		{ID: "expired", ResetType: "codexRateLimits", Status: "available", ExpiresAt: now.Add(-time.Minute).Unix()},
		{ID: "used", ResetType: "codexRateLimits", Status: "redeemed", ExpiresAt: now.Add(time.Minute).Unix()},
		{ID: "earlier", ResetType: "codexRateLimits", Status: "available", ExpiresAt: now.Add(time.Hour).Unix()},
	}}

	credit, ok := selectCodexResetCredit(credits, now)
	if !ok || credit.ID != "earlier" {
		t.Fatalf("selected credit = %+v, %v", credit, ok)
	}
	if _, ok := selectCodexResetCredit(codexRateLimitResetCredits{AvailableCount: 1}, now); ok {
		t.Fatal("availableCount without credit details must not arm")
	}
	if _, ok := selectCodexResetCredit(codexRateLimitResetCredits{
		AvailableCount: 0,
		Credits:        []codexRateLimitResetCredit{{ID: "stale", ResetType: "codexRateLimits", Status: "available", ExpiresAt: now.Add(time.Hour).Unix()}},
	}, now); ok {
		t.Fatal("availableCount zero must override a stale credit array")
	}
}

func TestShouldConsumeCodexResetPolicy(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	credit := codexRateLimitResetCredit{ExpiresAt: now.Add(time.Hour).Unix()}
	resetFar := now.Add(time.Hour).Unix()
	resetSoon := now.Add(5 * time.Minute).Unix()
	resetPast := now.Add(-time.Minute).Unix()
	weekly := int64(10080)
	short := int64(300)
	month := int64(30 * 24 * 60)

	tests := []struct {
		name   string
		limits codexRateLimitsResult
		credit codexRateLimitResetCredit
		want   bool
	}{
		{
			name: "threshold with distant natural reset",
			limits: generalLimits(codexRateLimitWindow{
				UsedPercent: 99, WindowDurationMins: &weekly, ResetsAt: &resetFar,
			}),
			credit: credit,
			want:   true,
		},
		{
			name: "wait for imminent natural reset",
			limits: generalLimits(codexRateLimitWindow{
				UsedPercent: 100, WindowDurationMins: &weekly, ResetsAt: &resetSoon,
			}),
			credit: credit,
		},
		{
			name: "unknown natural reset is not enough",
			limits: generalLimits(codexRateLimitWindow{
				UsedPercent: 100, WindowDurationMins: &weekly,
			}),
			credit: credit,
		},
		{
			name: "near-expiry credit with usage",
			limits: generalLimits(codexRateLimitWindow{
				UsedPercent: 1, WindowDurationMins: &weekly, ResetsAt: &resetSoon,
			}),
			credit: codexRateLimitResetCredit{ExpiresAt: now.Add(5 * time.Minute).Unix()},
			want:   true,
		},
		{
			name: "near-expiry credit without usage",
			limits: generalLimits(codexRateLimitWindow{
				UsedPercent: 0, WindowDurationMins: &weekly, ResetsAt: &resetSoon,
			}),
			credit: codexRateLimitResetCredit{ExpiresAt: now.Add(5 * time.Minute).Unix()},
		},
		{
			name: "near-expiry credit with stale usage window",
			limits: generalLimits(codexRateLimitWindow{
				UsedPercent: 50, WindowDurationMins: &weekly, ResetsAt: &resetPast,
			}),
			credit: codexRateLimitResetCredit{ExpiresAt: now.Add(5 * time.Minute).Unix()},
		},
		{
			name: "five-hour window at threshold",
			limits: codexRateLimitsResult{RateLimits: codexRateLimitSnapshot{
				LimitID:   "codex",
				Primary:   &codexRateLimitWindow{UsedPercent: 99, WindowDurationMins: &short, ResetsAt: &resetFar},
				Secondary: &codexRateLimitWindow{UsedPercent: 10, WindowDurationMins: &weekly, ResetsAt: &resetFar},
			}},
			credit: credit,
			want:   true,
		},
		{
			name: "five-hour usage spends a near-expiry credit",
			limits: codexRateLimitsResult{RateLimits: codexRateLimitSnapshot{
				LimitID:   "codex",
				Primary:   &codexRateLimitWindow{UsedPercent: 40, WindowDurationMins: &short, ResetsAt: &resetSoon},
				Secondary: &codexRateLimitWindow{UsedPercent: 0, WindowDurationMins: &weekly, ResetsAt: &resetFar},
			}},
			credit: codexRateLimitResetCredit{ExpiresAt: now.Add(5 * time.Minute).Unix()},
			want:   true,
		},
		{
			name: "window of another length at threshold is ignored",
			limits: codexRateLimitsResult{RateLimits: codexRateLimitSnapshot{
				LimitID:   "codex",
				Primary:   &codexRateLimitWindow{UsedPercent: 99, WindowDurationMins: &month, ResetsAt: &resetFar},
				Secondary: &codexRateLimitWindow{UsedPercent: 10, WindowDurationMins: &weekly, ResetsAt: &resetFar},
			}},
			credit: credit,
		},
		{
			name: "only a window of another length",
			limits: generalLimits(codexRateLimitWindow{
				UsedPercent: 100, WindowDurationMins: &month, ResetsAt: &resetFar,
			}),
			credit: credit,
		},
		{
			name: "spark never triggers",
			limits: codexRateLimitsResult{RateLimitsByLimitID: map[string]codexRateLimitSnapshot{
				"gpt-5.3-codex-spark": {
					LimitID: "gpt-5.3-codex-spark",
					Primary: &codexRateLimitWindow{UsedPercent: 100, ResetsAt: &resetFar},
				},
			}},
			credit: credit,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, _ := shouldConsumeCodexReset(test.limits, test.credit, now, codexResetSafetyWindow)
			if got != test.want {
				t.Fatalf("shouldConsume = %v, want %v", got, test.want)
			}
		})
	}
}

func TestCodexResetArmPinsCreditAndProtectsState(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/state/codex-reset.json"
	client := &fakeCodexResetClient{reads: []codexRateLimitsResult{{
		RateLimitResetCredits: codexRateLimitResetCredits{AvailableCount: 2, Credits: []codexRateLimitResetCredit{
			{ID: "credit-2", Title: "Later", ResetType: "codexRateLimits", Status: "available", ExpiresAt: now.Add(2 * time.Hour).Unix()},
			{ID: "credit-1", Title: "Soon", ResetType: "codexRateLimits", Status: "available", ExpiresAt: now.Add(time.Hour).Unix()},
		}},
	}}}
	status, err := runCodexResetAction("arm", resetDeps(path, now, func(context.Context) (codexResetClient, error) {
		return client, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !status.Armed || status.CreditID != "credit-1" || status.Title != "Soon" || status.CanArm {
		t.Fatalf("status = %+v", status)
	}
	state, err := loadCodexResetState(path)
	if err != nil {
		t.Fatal(err)
	}
	if !isUUID(state.IdempotencyKey) {
		t.Fatalf("idempotency key = %q", state.IdempotencyKey)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("state permissions = %o", got)
	}
	if info, err := os.Stat(path + ".lock"); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("lock permissions = %v, %v", info, err)
	}
}

func TestCodexResetArmRejectsMissingCreditDetails(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	client := &fakeCodexResetClient{reads: []codexRateLimitsResult{{
		RateLimitResetCredits: codexRateLimitResetCredits{AvailableCount: 1},
	}}}
	status, err := runCodexResetAction("arm", resetDeps(path, now, func(context.Context) (codexResetClient, error) {
		return client, nil
	}))
	if err == nil || status.Armed || status.State != "off" {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
}

func TestCodexResetArmReusesHealthyCachedLimits(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	deps := resetDeps(path, now, func(context.Context) (codexResetClient, error) {
		return nil, errors.New("cached arm must not open a provider client")
	})
	deps.RefreshPath = path + ".usage"
	want := triggeringLimits(armedResetState(now, "cached-credit"), now)
	want.RateLimitResetCredits.AvailableCountKnown = true
	if _, _, err := collectCachedCodexRateLimits(deps.RefreshPath, now, time.Hour, false, func() (codexRateLimitsResult, error) {
		return want, nil
	}); err != nil {
		t.Fatal(err)
	}
	deps.RefreshInterval = time.Hour
	status, err := runCodexResetAction("arm", deps)
	if err != nil || !status.Armed || status.CreditID != "cached-credit" {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
}

func TestCodexResetArmDoesNotReplaceExistingArmOnFailure(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	want := armedResetState(now, "pinned")
	if err := withCodexResetLock(path, func() error { return saveCodexResetState(path, want) }); err != nil {
		t.Fatal(err)
	}
	opened := false
	status, err := runCodexResetAction("arm", resetDeps(path, now, func(context.Context) (codexResetClient, error) {
		opened = true
		return nil, errors.New("must not open")
	}))
	if err == nil || opened || !status.Armed || status.CreditID != want.CreditID || !status.StateKnown {
		t.Fatalf("status = %+v, err = %v, opened = %v", status, err, opened)
	}
	got, err := loadCodexResetState(path)
	if err != nil || got.IdempotencyKey != want.IdempotencyKey || !got.Armed {
		t.Fatalf("saved state = %+v, err = %v", got, err)
	}
}

func TestCodexResetDisarmRecoversUnreadableState(t *testing.T) {
	path := t.TempDir() + "/codex-reset.json"
	if err := os.WriteFile(path, []byte(`{"armed":`), 0o600); err != nil {
		t.Fatal(err)
	}
	status, err := runCodexResetAction("disarm", resetDeps(path, time.Now(), nil))
	if err != nil || !status.StateKnown || status.Armed || status.State != "off" {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
	if _, err := loadCodexResetState(path); err != nil {
		t.Fatalf("replacement state unreadable: %v", err)
	}
}

func TestCodexResetCheckDoesNotUseStaleOrSubstituteCredit(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	state := armedResetState(now, "pinned")
	if err := withCodexResetLock(path, func() error { return saveCodexResetState(path, state) }); err != nil {
		t.Fatal(err)
	}
	resetFar := now.Add(time.Hour).Unix()
	client := &fakeCodexResetClient{reads: []codexRateLimitsResult{{
		RateLimits: codexRateLimitSnapshot{LimitID: "codex", Primary: &codexRateLimitWindow{UsedPercent: 100, ResetsAt: &resetFar}},
		RateLimitResetCredits: codexRateLimitResetCredits{AvailableCount: 1, Credits: []codexRateLimitResetCredit{
			{ID: "different", ResetType: "codexRateLimits", Status: "available", ExpiresAt: now.Add(time.Hour).Unix()},
		}},
	}}}
	status, err := runCodexResetAction("check", resetDeps(path, now, func(context.Context) (codexResetClient, error) {
		return client, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !status.Armed || status.State != "waiting" || client.consumeCall != 0 {
		t.Fatalf("status = %+v, consume calls = %d", status, client.consumeCall)
	}
}

func TestCodexResetCheckWaitsRatherThanUsingCachedLimits(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	state := armedResetState(now, "pinned")
	if err := withCodexResetLock(path, func() error { return saveCodexResetState(path, state) }); err != nil {
		t.Fatal(err)
	}
	deps := resetDeps(path, now, func(context.Context) (codexResetClient, error) {
		return nil, errors.New("cooldown check must not open a provider client")
	})
	deps.RefreshPath = path + ".usage"
	if _, _, err := collectCachedCodexRateLimits(deps.RefreshPath, now, time.Hour, false, func() (codexRateLimitsResult, error) {
		return triggeringLimits(state, now), nil
	}); err != nil {
		t.Fatal(err)
	}
	deps.RefreshInterval = time.Hour
	status, err := runCodexResetAction("check", deps)
	if err != nil || !status.Armed || status.State != "waiting" || !strings.Contains(status.Message, "fresh") {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
}

func TestCodexResetDoesNotConsumeWhenUsageInvalidationFails(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	state := armedResetState(now, "pinned")
	if err := withCodexResetLock(path, func() error { return saveCodexResetState(path, state) }); err != nil {
		t.Fatal(err)
	}
	client := &fakeCodexResetClient{reads: []codexRateLimitsResult{triggeringLimits(state, now)}}
	deps := resetDeps(path, now, func(context.Context) (codexResetClient, error) { return client, nil })
	deps.InvalidateUsage = func(string, time.Time, time.Duration) error { return errors.New("disk failure") }
	status, err := runCodexResetAction("check", deps)
	if err == nil || status.Armed || status.State != "error" || client.consumeCall != 0 || status.HistoryError != "" {
		t.Fatalf("status = %+v, err = %v, consumes = %d", status, err, client.consumeCall)
	}
	if strings.Contains(status.Error, "disk failure") {
		t.Fatalf("private invalidation error leaked: %q", status.Error)
	}
}

func TestCodexResetDisarmsBeforeConsumeAndDefersRefresh(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	state := armedResetState(now, "pinned")
	if err := withCodexResetLock(path, func() error { return saveCodexResetState(path, state) }); err != nil {
		t.Fatal(err)
	}
	limits := triggeringLimits(state, now)
	client := &fakeCodexResetClient{reads: []codexRateLimitsResult{limits, limits}}
	client.consume = func(id, key string) (string, error) {
		saved, err := loadCodexResetState(path)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Armed || saved.State != "attempted" || saved.LastAttemptAt == "" || saved.Message != codexResetOutcomeUnknown {
			t.Fatalf("state at consume = %+v", saved)
		}
		if id != state.CreditID || key != state.IdempotencyKey {
			t.Fatalf("consume args = %q, %q", id, key)
		}
		return "reset", nil
	}
	status, err := runCodexResetAction("check", resetDeps(path, now, func(context.Context) (codexResetClient, error) {
		return client, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if status.Armed || status.State != "completed" || status.Outcome != "reset" || status.Refreshed {
		t.Fatalf("status = %+v", status)
	}
	if client.readCount != 1 || client.consumeCall != 1 {
		t.Fatalf("reads = %d, consumes = %d", client.readCount, client.consumeCall)
	}
}

func TestCodexResetDoesNotConsumeWhenDisarmCannotBePersisted(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	dir := t.TempDir()
	path := dir + "/codex-reset.json"
	state := armedResetState(now, "pinned")
	if err := withCodexResetLock(path, func() error { return saveCodexResetState(path, state) }); err != nil {
		t.Fatal(err)
	}
	client := &fakeCodexResetClient{reads: []codexRateLimitsResult{triggeringLimits(state, now)}}
	client.readHook = func(index int) {
		if index == 0 {
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Error(err)
			}
		}
	}
	defer os.Chmod(dir, 0o700) //nolint:errcheck
	status, err := runCodexResetAction("check", resetDeps(path, now, func(context.Context) (codexResetClient, error) {
		return client, nil
	}))
	_ = os.Chmod(dir, 0o700)
	if err == nil {
		t.Skip("filesystem permissions did not reject the state write")
	}
	if client.consumeCall != 0 || !status.Armed || !status.StateKnown {
		t.Fatalf("status = %+v, consume calls = %d", status, client.consumeCall)
	}
	saved, loadErr := loadCodexResetState(path)
	if loadErr != nil || !saved.Armed {
		t.Fatalf("saved state = %+v, err = %v", saved, loadErr)
	}
}

func TestCodexResetConsumeErrorIsOneShot(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	state := armedResetState(now, "pinned")
	if err := withCodexResetLock(path, func() error { return saveCodexResetState(path, state) }); err != nil {
		t.Fatal(err)
	}
	client := &fakeCodexResetClient{
		reads: []codexRateLimitsResult{triggeringLimits(state, now)},
		consume: func(string, string) (string, error) {
			return "", context.DeadlineExceeded
		},
	}
	deps := resetDeps(path, now, func(context.Context) (codexResetClient, error) { return client, nil })
	status, err := runCodexResetAction("check", deps)
	if err == nil || status.Armed || status.State != "error" || !strings.Contains(status.Message, "unknown") {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
	if status.Error != "Codex app-server reset request timed out" {
		t.Fatalf("safe error = %q", status.Error)
	}
	status, err = runCodexResetAction("check", deps)
	if err != nil || status.Armed || client.consumeCall != 1 {
		t.Fatalf("second check status = %+v, err = %v, consumes = %d", status, err, client.consumeCall)
	}
}

func TestCodexResetProtocolOutcomesAreOneShot(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	for _, test := range []struct {
		outcome string
		wantErr bool
	}{
		{outcome: "reset"},
		{outcome: "alreadyRedeemed"},
		{outcome: "nothingToReset", wantErr: true},
		{outcome: "noCredit", wantErr: true},
	} {
		t.Run(test.outcome, func(t *testing.T) {
			path := t.TempDir() + "/codex-reset.json"
			state := armedResetState(now, "pinned")
			if err := withCodexResetLock(path, func() error { return saveCodexResetState(path, state) }); err != nil {
				t.Fatal(err)
			}
			client := &fakeCodexResetClient{reads: []codexRateLimitsResult{triggeringLimits(state, now), triggeringLimits(state, now)}}
			client.consume = func(string, string) (string, error) { return test.outcome, nil }
			status, err := runCodexResetAction("check", resetDeps(path, now, func(context.Context) (codexResetClient, error) {
				return client, nil
			}))
			if (err != nil) != test.wantErr {
				t.Fatalf("err = %v, wantErr = %v", err, test.wantErr)
			}
			if status.Armed || status.State != "completed" || status.Outcome != test.outcome || status.Refreshed || client.consumeCall != 1 {
				t.Fatalf("status = %+v, consume calls = %d", status, client.consumeCall)
			}
		})
	}
}

func TestCodexResetKnownOutcomeStaysOffWithDeferredRefresh(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	state := armedResetState(now, "pinned")
	if err := withCodexResetLock(path, func() error { return saveCodexResetState(path, state) }); err != nil {
		t.Fatal(err)
	}
	client := &fakeCodexResetClient{
		reads:    []codexRateLimitsResult{triggeringLimits(state, now)},
		readErrs: []error{nil, errors.New("private backend failure body")},
	}
	status, err := runCodexResetAction("check", resetDeps(path, now, func(context.Context) (codexResetClient, error) {
		return client, nil
	}))
	if err != nil || status.Armed || status.Outcome != "reset" || status.Refreshed || client.consumeCall != 1 || client.readCount != 1 {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
	if status.Error != "" {
		t.Fatalf("unexpected deferred refresh result = %+v", status)
	}
}

func TestSafeCodexResetErrorDoesNotExposeServerBody(t *testing.T) {
	err := codexRPCError{Code: -32601}
	if got := safeCodexResetError(err); got != codexResetProtocolFailure || strings.Contains(got, "32601") {
		t.Fatalf("safe error = %q", got)
	}
}

func TestCodexResetUsesClockAfterFreshRead(t *testing.T) {
	before := mustParseTime(t, "2026-09-08T12:00:00Z")
	after := before.Add(2 * time.Hour)
	path := t.TempDir() + "/codex-reset.json"
	state := armedResetState(before, "pinned")
	if err := withCodexResetLock(path, func() error { return saveCodexResetState(path, state) }); err != nil {
		t.Fatal(err)
	}
	client := &fakeCodexResetClient{reads: []codexRateLimitsResult{triggeringLimits(state, before)}}
	var clockCalls int
	deps := resetDeps(path, before, func(context.Context) (codexResetClient, error) { return client, nil })
	deps.Now = func() time.Time {
		clockCalls++
		if clockCalls == 1 {
			return before
		}
		return after
	}
	status, err := runCodexResetAction("check", deps)
	if err != nil {
		t.Fatal(err)
	}
	if client.consumeCall != 0 || !status.Armed || status.State != "waiting" {
		t.Fatalf("status = %+v, consume calls = %d", status, client.consumeCall)
	}
}

func TestCodexResetConcurrentChecksConsumeExactlyOnce(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	state := armedResetState(now, "pinned")
	if err := withCodexResetLock(path, func() error { return saveCodexResetState(path, state) }); err != nil {
		t.Fatal(err)
	}
	var consumes atomic.Int32
	open := func(context.Context) (codexResetClient, error) {
		client := &fakeCodexResetClient{reads: []codexRateLimitsResult{triggeringLimits(state, now), triggeringLimits(state, now)}}
		client.consume = func(string, string) (string, error) {
			consumes.Add(1)
			time.Sleep(20 * time.Millisecond)
			return "reset", nil
		}
		return client, nil
	}
	deps := resetDeps(path, now, open)
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			_, err := runCodexResetAction("check", deps)
			results <- err
		}()
	}
	close(start)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if got := consumes.Load(); got != 1 {
		t.Fatalf("consume calls = %d", got)
	}
}

func TestCodexResetUnreadableStateIsUnknown(t *testing.T) {
	path := t.TempDir() + "/codex-reset.json"
	if err := os.WriteFile(path, []byte(`{"armed":`), 0o600); err != nil {
		t.Fatal(err)
	}
	status, err := runCodexResetAction("status", resetDeps(path, time.Now(), nil))
	if err == nil || status.StateKnown || status.State != "error" || status.CanArm || !strings.Contains(status.Message, "unknown") {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
}

func TestCodexResetLockAcquisitionIsBounded(t *testing.T) {
	path := t.TempDir() + "/codex-reset.json"
	locked := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- withCodexResetLock(path, func() error {
			close(locked)
			<-release
			return nil
		})
	}()
	<-locked
	started := time.Now()
	err := withCodexResetLockTimeout(path, 75*time.Millisecond, func() error {
		t.Fatal("contended lock callback ran")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("lock error = %v", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("lock wait was not bounded: %v", elapsed)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestCodexAppServerClientProtocolUsesPinnedCreditAndRefresh(t *testing.T) {
	if os.Getenv("DANKAIUSAGE_CODEX_RESET_HELPER") == "1" {
		runDummyCodexAppServer(t)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	t.Setenv("DANKAIUSAGE_CODEX_RESET_HELPER", "1")
	client, err := newCodexAppServerClient(ctx, os.Args[0], "-test.run=TestCodexAppServerClientProtocolUsesPinnedCreditAndRefresh")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.ReadRateLimits(); err != nil {
		t.Fatal(err)
	}
	outcome, err := client.ConsumeReset("credit-pinned", "123e4567-e89b-42d3-a456-426614174000")
	if err != nil || outcome != "reset" {
		t.Fatalf("outcome = %q, err = %v", outcome, err)
	}
	if _, err := client.ReadRateLimits(); err != nil {
		t.Fatal(err)
	}
}

func runDummyCodexAppServer(t *testing.T) {
	scanner := bufio.NewScanner(os.Stdin)
	readCount := 0
	for scanner.Scan() {
		var request struct {
			ID     int            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &request); err != nil {
			os.Exit(2)
		}
		var result any = map[string]any{}
		switch request.Method {
		case "initialize":
		case "account/rateLimits/read":
			readCount++
			result = map[string]any{"rateLimits": map[string]any{"limitId": "codex"}}
		case "account/rateLimitResetCredit/consume":
			if request.Params["creditId"] != "credit-pinned" || request.Params["idempotencyKey"] != "123e4567-e89b-42d3-a456-426614174000" {
				os.Exit(3)
			}
			result = map[string]string{"outcome": "reset"}
		default:
			os.Exit(4)
		}
		response, _ := json.Marshal(map[string]any{"id": request.ID, "result": result})
		_, _ = os.Stdout.Write(append(response, '\n'))
		if readCount == 2 {
			return
		}
	}
}

func generalLimits(window codexRateLimitWindow) codexRateLimitsResult {
	return codexRateLimitsResult{RateLimits: codexRateLimitSnapshot{
		LimitID: "codex",
		Primary: &window,
	}}
}

func armedResetState(now time.Time, creditID string) codexResetState {
	return codexResetState{
		Version:        codexResetStateVersion,
		Armed:          true,
		CreditID:       creditID,
		Title:          "Earned reset",
		ResetType:      "codexRateLimits",
		ExpiresAt:      now.Add(time.Hour).UTC().Format(time.RFC3339),
		IdempotencyKey: "123e4567-e89b-42d3-a456-426614174000",
		State:          "armed",
		Message:        "Automatic Codex reset is armed",
	}
}

func triggeringLimits(state codexResetState, now time.Time) codexRateLimitsResult {
	resetAt := now.Add(time.Hour).Unix()
	expiresAt, _ := time.Parse(time.RFC3339, state.ExpiresAt)
	limits := generalLimits(codexRateLimitWindow{UsedPercent: 99, ResetsAt: &resetAt})
	limits.RateLimitResetCredits.Credits = []codexRateLimitResetCredit{{
		ID: state.CreditID, ResetType: state.ResetType, Status: "available", ExpiresAt: expiresAt.Unix(),
	}}
	limits.RateLimitResetCredits.AvailableCount = 1
	return limits
}

func resetDeps(path string, now time.Time, open func(context.Context) (codexResetClient, error)) codexResetDeps {
	if open == nil {
		open = func(context.Context) (codexResetClient, error) { return nil, errors.New("not used") }
	}
	return codexResetDeps{Now: func() time.Time { return now }, StatePath: path, OpenClient: open, Timeout: time.Second}
}

func isUUID(value string) bool {
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
		return false
	}
	for index, char := range value {
		if index == 8 || index == 13 || index == 18 || index == 23 {
			continue
		}
		if !strings.ContainsRune("0123456789abcdef", char) {
			return false
		}
	}
	return true
}

func guardLimits(now time.Time, usedPercent float64, credits ...codexRateLimitResetCredit) codexRateLimitsResult {
	resetAt := now.Add(3 * time.Hour).Unix()
	weekly := int64(10080)
	limits := generalLimits(codexRateLimitWindow{UsedPercent: usedPercent, WindowDurationMins: &weekly, ResetsAt: &resetAt})
	limits.RateLimitResetCredits.Credits = credits
	limits.RateLimitResetCredits.AvailableCount = len(credits)
	return limits
}

func guardCredit(id string, expiresAt time.Time) codexRateLimitResetCredit {
	return codexRateLimitResetCredit{ID: id, Title: "Earned " + id, ResetType: "codexRateLimits", Status: "available", ExpiresAt: expiresAt.Unix()}
}

func guardOnState() codexResetState {
	state := defaultCodexResetState()
	state.Guard.On = true
	state.Guard.State = "watching"
	return state
}

func saveTestResetState(t *testing.T, path string, state codexResetState) {
	t.Helper()
	if err := withCodexResetLock(path, func() error { return saveCodexResetState(path, state) }); err != nil {
		t.Fatal(err)
	}
}

// guardCheck runs one check at now against a fresh fake client returning limits.
func guardCheck(t *testing.T, path string, now time.Time, limits codexRateLimitsResult, consume func(string, string) (string, error)) (codexResetStatus, error, *fakeCodexResetClient) {
	t.Helper()
	client := &fakeCodexResetClient{reads: []codexRateLimitsResult{limits}, consume: consume}
	status, err := runCodexResetAction("check", resetDeps(path, now, func(context.Context) (codexResetClient, error) {
		return client, nil
	}))
	return status, err, client
}

func TestCodexResetGuardWindowCoversRefreshInterval(t *testing.T) {
	for _, test := range []struct {
		interval time.Duration
		want     time.Duration
	}{
		{0, 30 * time.Minute},
		{3 * time.Minute, 30 * time.Minute},
		{5 * time.Minute, 30 * time.Minute},
		{20 * time.Minute, time.Hour},
		{time.Hour, 3 * time.Hour},
	} {
		if got := codexResetGuardWindow(test.interval); got != test.want {
			t.Fatalf("window(%v) = %v, want %v", test.interval, got, test.want)
		}
	}
}

func TestCodexResetGuardIsOffByDefault(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	status, err := runCodexResetAction("status", resetDeps(path, now, nil))
	if err != nil || status.ExpiryGuard || status.ExpiryGuardState != "off" || status.ExpiryGuardWindowMinutes != 0 {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
	// With neither control on, check never contacts Codex.
	status, err = runCodexResetAction("check", resetDeps(path, now, func(context.Context) (codexResetClient, error) {
		t.Fatal("check with both controls off opened a client")
		return nil, nil
	}))
	if err != nil || status.ExpiryGuard || status.Armed {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
	// A state file written before the guard existed reads as guard off.
	if err := os.WriteFile(path, []byte(`{"version":1,"armed":false,"state":"off","message":"Automatic Codex reset is off"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	status, err = runCodexResetAction("status", resetDeps(path, now, nil))
	if err != nil || !status.StateKnown || status.ExpiryGuard {
		t.Fatalf("legacy status = %+v, err = %v", status, err)
	}
}

func TestCodexResetGuardTogglesIndependentlyOfOneShot(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	armed := armedResetState(now, "pinned")
	saveTestResetState(t, path, armed)
	deps := resetDeps(path, now, func(context.Context) (codexResetClient, error) {
		t.Fatal("toggling the guard opened a client")
		return nil, nil
	})

	status, err := runCodexResetAction("expiry-on", deps)
	if err != nil || !status.ExpiryGuard || !status.Armed || status.CreditID != "pinned" || status.ExpiryGuardWindowMinutes != 30 {
		t.Fatalf("expiry-on status = %+v, err = %v", status, err)
	}
	if status, err = runCodexResetAction("expiry-on", deps); err != nil || !status.ExpiryGuard {
		t.Fatalf("repeated expiry-on = %+v, err = %v", status, err)
	}
	status, err = runCodexResetAction("disarm", deps)
	if err != nil || status.Armed || !status.ExpiryGuard {
		t.Fatalf("disarm status = %+v, err = %v", status, err)
	}
	saveTestResetState(t, path, func() codexResetState {
		state := armedResetState(now, "pinned")
		state.Guard.On = true
		return state
	}())
	status, err = runCodexResetAction("expiry-off", deps)
	if err != nil || status.ExpiryGuard || status.ExpiryGuardState != "off" || !status.Armed {
		t.Fatalf("expiry-off status = %+v, err = %v", status, err)
	}
	saved, err := loadCodexResetState(path)
	if err != nil || saved.IdempotencyKey != armed.IdempotencyKey || saved.Guard.On {
		t.Fatalf("saved = %+v, err = %v", saved, err)
	}
}

func TestCodexResetGuardUsesCreditNearExpiry(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	dir := t.TempDir()
	path := dir + "/codex-reset.json"
	saveTestResetState(t, path, guardOnState())
	limits := guardLimits(now, 5, guardCredit("later", now.Add(5*time.Hour)), guardCredit("soon", now.Add(20*time.Minute)))
	var usedKey string
	status, err, client := guardCheck(t, path, now, limits, func(id, key string) (string, error) {
		saved, err := loadCodexResetState(path)
		if err != nil {
			t.Fatal(err)
		}
		if !saved.Guard.On || saved.Guard.State != "attempted" || saved.Guard.CreditID != "soon" || saved.Guard.IdempotencyKey != key {
			t.Fatalf("state at consume = %+v", saved.Guard)
		}
		if len(saved.Guard.Attempted) != 1 || saved.Guard.Attempted[0].CreditID != "soon" || saved.Guard.Attempted[0].By != "expiryGuard" {
			t.Fatalf("attempts at consume = %+v", saved.Guard.Attempted)
		}
		cache, err := loadCodexUsageCache(dir + "/codex-usage.json")
		if err != nil || !cache.Invalidated {
			t.Fatalf("usage cache not invalidated before consume: %+v, %v", cache, err)
		}
		if id != "soon" || !isUUID(key) {
			t.Fatalf("consume args = %q, %q", id, key)
		}
		usedKey = key
		return "reset", nil
	})
	if err != nil || client.consumeCall != 1 {
		t.Fatalf("status = %+v, err = %v, consumes = %d", status, err, client.consumeCall)
	}
	if !status.ExpiryGuard || status.ExpiryGuardState != "completed" || status.ExpiryGuardOutcome != "reset" ||
		status.ExpiryGuardCreditID != "soon" || status.ExpiryGuardLastAttemptAt == "" || status.Armed || status.HistoryError != "" {
		t.Fatalf("status = %+v", status)
	}
	history, err := loadUsageHistoryState(dir + "/usage-history.json")
	if err != nil || len(history.Events) != 1 || history.Events[0].Source != "plugin_reset" {
		t.Fatalf("history = %+v, err = %v", history.Events, err)
	}
	saved, err := loadCodexResetState(path)
	if err != nil || saved.Guard.IdempotencyKey != usedKey {
		t.Fatalf("saved = %+v, err = %v", saved.Guard, err)
	}
}

func TestCodexResetGuardIgnoresThresholdOutsideWindow(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	saveTestResetState(t, path, guardOnState())
	expiresAt := now.Add(45 * time.Minute)
	status, err, client := guardCheck(t, path, now, guardLimits(now, 100, guardCredit("credit", expiresAt)), nil)
	if err != nil || client.consumeCall != 0 {
		t.Fatalf("status = %+v, err = %v, consumes = %d", status, err, client.consumeCall)
	}
	if !status.ExpiryGuard || status.ExpiryGuardState != "watching" || status.ExpiryGuardNextCreditID != "credit" ||
		status.ExpiryGuardNextExpiresAt != expiresAt.UTC().Format(time.RFC3339) || !strings.Contains(status.ExpiryGuardMessage, "about to expire") {
		t.Fatalf("status = %+v", status)
	}
}

func TestCodexResetGuardWindowFollowsRefreshInterval(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	saveTestResetState(t, path, guardOnState())
	client := &fakeCodexResetClient{reads: []codexRateLimitsResult{guardLimits(now, 5, guardCredit("credit", now.Add(50*time.Minute)))}}
	deps := resetDeps(path, now, func(context.Context) (codexResetClient, error) { return client, nil })
	deps.RefreshInterval = 20 * time.Minute
	status, err := runCodexResetAction("check", deps)
	if err != nil || client.consumeCall != 1 || status.ExpiryGuardWindowMinutes != 60 {
		t.Fatalf("status = %+v, err = %v, consumes = %d", status, err, client.consumeCall)
	}
}

func TestCodexResetGuardNeedsLiveGeneralUsage(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	resetFar := now.Add(time.Hour).Unix()
	credit := guardCredit("credit", now.Add(10*time.Minute))
	sparkOnly := codexRateLimitsResult{
		RateLimitsByLimitID: map[string]codexRateLimitSnapshot{
			"gpt-5.3-codex-spark": {LimitID: "gpt-5.3-codex-spark", Primary: &codexRateLimitWindow{UsedPercent: 100, ResetsAt: &resetFar}},
		},
		RateLimitResetCredits: codexRateLimitResetCredits{AvailableCount: 1, Credits: []codexRateLimitResetCredit{credit}},
	}
	for name, limits := range map[string]codexRateLimitsResult{
		"zero usage": guardLimits(now, 0, credit),
		"spark only": sparkOnly,
	} {
		t.Run(name, func(t *testing.T) {
			path := t.TempDir() + "/codex-reset.json"
			saveTestResetState(t, path, guardOnState())
			status, err, client := guardCheck(t, path, now, limits, nil)
			if err != nil || client.consumeCall != 0 || !status.ExpiryGuard || status.ExpiryGuardState != "watching" {
				t.Fatalf("status = %+v, err = %v, consumes = %d", status, err, client.consumeCall)
			}
		})
	}
}

func TestCodexResetGuardStaysOnForTheNextCredit(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	saveTestResetState(t, path, guardOnState())
	first := guardCredit("first", now.Add(20*time.Minute))
	second := guardCredit("second", now.Add(40*time.Minute))
	status, err, client := guardCheck(t, path, now, guardLimits(now, 5, first, second), nil)
	if err != nil || client.consumeCall != 1 || status.ExpiryGuardCreditID != "first" || !status.ExpiryGuard {
		t.Fatalf("first status = %+v, err = %v", status, err)
	}
	// The provider may still list the redeemed credit; the guard moves on.
	later := now.Add(15 * time.Minute)
	var consumed []string
	status, err, client = guardCheck(t, path, later, guardLimits(later, 5, first, second), func(id, _ string) (string, error) {
		consumed = append(consumed, id)
		return "reset", nil
	})
	if err != nil || client.consumeCall != 1 || len(consumed) != 1 || consumed[0] != "second" || !status.ExpiryGuard || status.ExpiryGuardState != "completed" {
		t.Fatalf("second status = %+v, err = %v, consumed = %v", status, err, consumed)
	}
	if status.ExpiryGuardNextCreditID != "" || status.ExpiryGuardNextExpiresAt != "" {
		t.Fatalf("a used credit is still shown as the watched one: %+v", status)
	}
}

// The provider may list a tried credit again with a later expiry, even after
// the first expiry has passed; neither control may try it a second time.
func TestCodexResetGuardNeverRetriesExtendedCredit(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	saveTestResetState(t, path, guardOnState())
	_, err, client := guardCheck(t, path, now, guardLimits(now, 5, guardCredit("credit", now.Add(20*time.Minute))), func(string, string) (string, error) {
		return "", context.DeadlineExceeded
	})
	if err == nil || client.consumeCall != 1 {
		t.Fatalf("err = %v, consumes = %d", err, client.consumeCall)
	}
	// A check after the first expiry, before the provider extends it.
	expired := now.Add(25 * time.Minute)
	if _, err, _ := guardCheck(t, path, expired, guardLimits(expired, 5), nil); err != nil {
		t.Fatal(err)
	}
	later := now.Add(35 * time.Minute)
	status, err, client := guardCheck(t, path, later, guardLimits(later, 5, guardCredit("credit", now.Add(45*time.Minute))), nil)
	if err != nil || client.consumeCall != 0 || status.ExpiryGuardNextCreditID != "" {
		t.Fatalf("status = %+v, err = %v, consumes = %d", status, err, client.consumeCall)
	}
}

func TestCodexResetGuardNeverRetriesUnknownOutcome(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	saveTestResetState(t, path, guardOnState())
	credit := guardCredit("credit", now.Add(25*time.Minute))
	status, err, client := guardCheck(t, path, now, guardLimits(now, 5, credit), func(string, string) (string, error) {
		return "", context.DeadlineExceeded
	})
	if err == nil || client.consumeCall != 1 || !status.ExpiryGuard || status.ExpiryGuardState != "error" ||
		status.ExpiryGuardMessage != codexResetGuardOutcomeUnknown || status.HistoryError != "" ||
		status.ExpiryGuardError == "" || status.Error != "" {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
	// The uncertain result stays visible, and the credit is not retried.
	later := now.Add(10 * time.Minute)
	status, err, client = guardCheck(t, path, later, guardLimits(later, 5, credit), nil)
	if err != nil || client.consumeCall != 0 || !status.ExpiryGuard || status.ExpiryGuardNextCreditID != "" ||
		status.ExpiryGuardState != "error" || status.ExpiryGuardMessage != codexResetGuardOutcomeUnknown {
		t.Fatalf("retry status = %+v, err = %v, consumes = %d", status, err, client.consumeCall)
	}
	// Once that credit has expired, the guard returns to ordinary status.
	expired := now.Add(30 * time.Minute)
	status, err, _ = guardCheck(t, path, expired, guardLimits(expired, 5), nil)
	if err != nil || status.ExpiryGuardState != "watching" || status.ExpiryGuardMessage == codexResetGuardOutcomeUnknown {
		t.Fatalf("after expiry status = %+v, err = %v", status, err)
	}
}

// A one-shot attempt saved before the guard's attempt list existed leaves only
// the one-shot's own record; the guard must not retry that credit.
func TestCodexResetGuardSkipsLegacyOneShotAttempt(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	state := armedResetState(now, "legacy")
	state.Armed = false
	state.State = "error"
	state.Message = codexResetOutcomeUnknown
	state.LastAttemptAt = now.Add(-time.Hour).UTC().Format(time.RFC3339)
	state.Guard.On = true
	saveTestResetState(t, path, state)
	status, err, client := guardCheck(t, path, now, guardLimits(now, 5, guardCredit("legacy", now.Add(20*time.Minute))), nil)
	if err != nil || client.consumeCall != 0 || status.ExpiryGuardNextCreditID != "" {
		t.Fatalf("status = %+v, err = %v, consumes = %d", status, err, client.consumeCall)
	}
}

// A guard error is reported in its own field, never as a one-shot error.
func TestCodexResetGuardErrorsStayOffTheOneShot(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	saveTestResetState(t, path, guardOnState())
	status, err := runCodexResetAction("check", resetDeps(path, now, func(context.Context) (codexResetClient, error) {
		return nil, errors.New("unavailable")
	}))
	if err == nil || status.Error != "" || status.ExpiryGuardError == "" || status.State != "off" || status.ExpiryGuardState != "error" {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
}

func TestCodexResetGuardSkipsUnsupportedOutcomeCredit(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	saveTestResetState(t, path, guardOnState())
	credit := guardCredit("credit", now.Add(25*time.Minute))
	status, err, _ := guardCheck(t, path, now, guardLimits(now, 5, credit), func(string, string) (string, error) {
		return "surprise", nil
	})
	if err == nil || status.ExpiryGuardState != "error" || !status.ExpiryGuard {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
	later := now.Add(10 * time.Minute)
	if _, err, client := guardCheck(t, path, later, guardLimits(later, 5, credit), nil); err != nil || client.consumeCall != 0 {
		t.Fatalf("retried after unknown outcome: err = %v", err)
	}
}

func TestCodexResetGuardAndOneShotConsumeOncePerCheck(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	state := armedResetState(now, "pinned")
	state.ExpiresAt = now.Add(20 * time.Minute).UTC().Format(time.RFC3339)
	state.Guard.On = true
	state.Guard.NextCreditID = "pinned"
	state.Guard.NextTitle = "Usage reset"
	state.Guard.NextExpiresAt = state.ExpiresAt
	saveTestResetState(t, path, state)
	pinned := guardCredit("pinned", now.Add(20*time.Minute))
	other := guardCredit("other", now.Add(25*time.Minute))

	// The one-shot fires at 99% and the guard waits for the next check.
	var consumed []string
	record := func(id, _ string) (string, error) {
		consumed = append(consumed, id)
		return "reset", nil
	}
	status, err, _ := guardCheck(t, path, now, guardLimits(now, 99, pinned, other), record)
	if err != nil || len(consumed) != 1 || consumed[0] != "pinned" || status.Armed || !status.ExpiryGuard || status.State != "completed" {
		t.Fatalf("status = %+v, err = %v, consumed = %v", status, err, consumed)
	}
	if status.ExpiryGuardNextCreditID != "" || status.ExpiryGuardNextExpiresAt != "" {
		t.Fatalf("the used credit is still shown as the watched one: %+v", status)
	}
	// The guard never redeems the credit the one-shot already attempted.
	later := now.Add(10 * time.Minute)
	status, err, _ = guardCheck(t, path, later, guardLimits(later, 5, pinned, other), record)
	if err != nil || len(consumed) != 2 || consumed[1] != "other" {
		t.Fatalf("status = %+v, err = %v, consumed = %v", status, err, consumed)
	}
}

func TestCodexResetGuardSkipsCreditPinnedByOneShot(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	state := armedResetState(now, "pinned")
	state.ExpiresAt = now.Add(5 * time.Hour).UTC().Format(time.RFC3339)
	state.Guard.On = true
	saveTestResetState(t, path, state)
	pinned := guardCredit("pinned", now.Add(5*time.Hour))
	other := guardCredit("other", now.Add(20*time.Minute))
	var consumed []string
	status, err, _ := guardCheck(t, path, now, guardLimits(now, 5, pinned, other), func(id, _ string) (string, error) {
		consumed = append(consumed, id)
		return "reset", nil
	})
	if err != nil || len(consumed) != 1 || consumed[0] != "other" || !status.Armed || status.CreditID != "pinned" {
		t.Fatalf("status = %+v, err = %v, consumed = %v", status, err, consumed)
	}
}

// The guard leaves a pinned credit to the one-shot, so with the guard on the
// one-shot's expiry fallback uses the guard's wider window; a credit pinned by
// the one-shot cannot fall through the gap between the two windows.
func TestCodexResetOneShotUsesGuardWindowWhenGuardIsOn(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	pinned := guardCredit("pinned", now.Add(20*time.Minute))
	for _, guardOn := range []bool{false, true} {
		path := t.TempDir() + "/codex-reset.json"
		state := armedResetState(now, "pinned")
		state.ExpiresAt = now.Add(20 * time.Minute).UTC().Format(time.RFC3339)
		state.Guard.On = guardOn
		saveTestResetState(t, path, state)
		var consumed []string
		var keys []string
		status, err, _ := guardCheck(t, path, now, guardLimits(now, 5, pinned), func(id, key string) (string, error) {
			consumed = append(consumed, id)
			keys = append(keys, key)
			return "reset", nil
		})
		if !guardOn {
			if err != nil || len(consumed) != 0 || !status.Armed || status.State != "waiting" {
				t.Fatalf("guard off: status = %+v, err = %v, consumed = %v", status, err, consumed)
			}
			continue
		}
		if err != nil || len(consumed) != 1 || consumed[0] != "pinned" || keys[0] != state.IdempotencyKey ||
			status.Armed || status.State != "completed" || !status.ExpiryGuard || status.ExpiryGuardLastAttemptAt != "" {
			t.Fatalf("guard on: status = %+v, err = %v, consumed = %v", status, err, consumed)
		}
	}
}

func TestCodexResetGuardWaitsRatherThanUsingCachedLimits(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	saveTestResetState(t, path, guardOnState())
	deps := resetDeps(path, now, func(context.Context) (codexResetClient, error) {
		return nil, errors.New("cooldown check must not open a provider client")
	})
	deps.RefreshPath = path + ".usage"
	if _, _, err := collectCachedCodexRateLimits(deps.RefreshPath, now, time.Hour, false, func() (codexRateLimitsResult, error) {
		return guardLimits(now, 5, guardCredit("credit", now.Add(10*time.Minute))), nil
	}); err != nil {
		t.Fatal(err)
	}
	deps.RefreshInterval = time.Hour
	status, err := runCodexResetAction("check", deps)
	if err != nil || !status.ExpiryGuard || status.ExpiryGuardState != "waiting" || !strings.Contains(status.ExpiryGuardMessage, "fresh") {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
	// The check reports when the cooldown ends, so the widget can retry it
	// then instead of letting a summary take the fresh read.
	if status.RetryAt != now.Add(time.Hour).UTC().Format(time.RFC3339) {
		t.Fatalf("retryAt = %q", status.RetryAt)
	}
}

// When the provider changes the pinned credit's expiry, the one-shot can no
// longer use it, so the guard must not leave it to the one-shot.
func TestCodexResetGuardUsesPinnedCreditTheOneShotCannotMatch(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	state := armedResetState(now, "pinned")
	state.ExpiresAt = now.Add(5 * time.Hour).UTC().Format(time.RFC3339)
	state.Guard.On = true
	saveTestResetState(t, path, state)
	var consumed []string
	var keys []string
	status, err, _ := guardCheck(t, path, now, guardLimits(now, 5, guardCredit("pinned", now.Add(20*time.Minute))), func(id, key string) (string, error) {
		consumed = append(consumed, id)
		keys = append(keys, key)
		return "reset", nil
	})
	if err != nil || len(consumed) != 1 || consumed[0] != "pinned" || keys[0] == state.IdempotencyKey || status.ExpiryGuardCreditID != "pinned" {
		t.Fatalf("status = %+v, err = %v, consumed = %v", status, err, consumed)
	}
}

func TestCodexResetOffActionsRecoverMalformedGuardState(t *testing.T) {
	for _, action := range []string{"expiry-off", "disarm"} {
		t.Run(action, func(t *testing.T) {
			path := t.TempDir() + "/codex-reset.json"
			damaged := `{"version":1,"state":"off","message":"","expiryGuard":{"on":true,"attempted":[{"creditId":"","expiresAt":"soon"}]}}`
			if err := os.WriteFile(path, []byte(damaged), 0o600); err != nil {
				t.Fatal(err)
			}
			status, err := runCodexResetAction("status", resetDeps(path, time.Now(), nil))
			if err == nil || status.StateKnown {
				t.Fatalf("damaged status = %+v, err = %v", status, err)
			}
			if _, err := runCodexResetAction("expiry-on", resetDeps(path, time.Now(), nil)); err == nil {
				t.Fatal("expiry-on accepted unreadable state")
			}
			status, err = runCodexResetAction(action, resetDeps(path, time.Now(), nil))
			if err != nil || !status.StateKnown || status.Armed || status.ExpiryGuard || status.ExpiryGuardState != "off" {
				t.Fatalf("recovered status = %+v, err = %v", status, err)
			}
			if _, err := loadCodexResetState(path); err != nil {
				t.Fatalf("replacement state unreadable: %v", err)
			}
		})
	}
}

func TestCodexResetArmKeepsGuard(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	saveTestResetState(t, path, guardOnState())
	client := &fakeCodexResetClient{reads: []codexRateLimitsResult{guardLimits(now, 5, guardCredit("credit", now.Add(time.Hour)))}}
	status, err := runCodexResetAction("arm", resetDeps(path, now, func(context.Context) (codexResetClient, error) { return client, nil }))
	if err != nil || !status.Armed || !status.ExpiryGuard {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
}

// The legacy attempt is migrated into the shared list, so turning the
// one-shot's record off with disarm cannot make the credit selectable again.
func TestCodexResetLegacyAttemptSurvivesDisarm(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	state := armedResetState(now, "legacy")
	state.Armed = false
	state.State = "error"
	state.Message = codexResetOutcomeUnknown
	state.LastAttemptAt = now.Add(-time.Hour).UTC().Format(time.RFC3339)
	state.Guard.On = true
	saveTestResetState(t, path, state)
	if _, err := runCodexResetAction("disarm", resetDeps(path, now, nil)); err != nil {
		t.Fatal(err)
	}
	saved, err := loadCodexResetState(path)
	if err != nil || saved.CreditID != "" || !saved.Guard.On || len(saved.Guard.Attempted) != 1 || saved.Guard.Attempted[0].CreditID != "legacy" {
		t.Fatalf("saved = %+v, err = %v", saved, err)
	}
	status, err, client := guardCheck(t, path, now, guardLimits(now, 5, guardCredit("legacy", now.Add(20*time.Minute))), nil)
	if err != nil || client.consumeCall != 0 || status.ExpiryGuardNextCreditID != "" {
		t.Fatalf("status = %+v, err = %v, consumes = %d", status, err, client.consumeCall)
	}
}

func TestCodexResetArmSkipsTriedCredits(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	state := guardOnState()
	tried := guardCredit("tried", now.Add(time.Hour))
	state.Guard.Attempted = appendCodexResetAttempt(nil, tried, now.Add(-time.Minute), "expiryGuard")
	saveTestResetState(t, path, state)
	client := &fakeCodexResetClient{reads: []codexRateLimitsResult{guardLimits(now, 5, tried, guardCredit("fresh", now.Add(2*time.Hour)))}}
	status, err := runCodexResetAction("arm", resetDeps(path, now, func(context.Context) (codexResetClient, error) { return client, nil }))
	if err != nil || !status.Armed || status.CreditID != "fresh" || !status.ExpiryGuard {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
}

func TestCodexResetGuardHistoryErrorStaysOnTheGuard(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	dir := t.TempDir()
	path := dir + "/codex-reset.json"
	saveTestResetState(t, path, guardOnState())
	// A directory where the history file belongs makes recording fail.
	if err := os.Mkdir(dir+"/usage-history.json", 0o700); err != nil {
		t.Fatal(err)
	}
	status, err, client := guardCheck(t, path, now, guardLimits(now, 5, guardCredit("soon", now.Add(20*time.Minute))), func(string, string) (string, error) {
		return "reset", nil
	})
	if err != nil || client.consumeCall != 1 || status.HistoryError != "" || status.ExpiryGuardError == "" || status.Error != "" ||
		status.ExpiryGuardUnresolved {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
}

func TestCodexResetLoadRewordsLegacyUnknownOutcome(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	state := armedResetState(now, "legacy")
	state.Armed = false
	state.State = "error"
	state.Message = codexResetLegacyOutcomeUnknown
	state.LastAttemptAt = now.UTC().Format(time.RFC3339)
	saveTestResetState(t, path, state)
	status, err := runCodexResetAction("status", resetDeps(path, now, nil))
	if err != nil || status.Message != codexResetOutcomeUnknown {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
}

// After the guard tried a pinned credit, the one-shot never sends it again,
// even if the credit later matches its pin and reaches 99%.
func TestCodexResetOneShotTurnsOffAfterGuardTriedItsCredit(t *testing.T) {
	now := mustParseTime(t, "2026-09-08T12:00:00Z")
	path := t.TempDir() + "/codex-reset.json"
	state := armedResetState(now, "pinned")
	state.Guard.On = true
	pinned := guardCredit("pinned", mustParseTime(t, state.ExpiresAt))
	state.Guard.Attempted = appendCodexResetAttempt(nil, pinned, now.Add(-time.Minute), "expiryGuard")
	saveTestResetState(t, path, state)
	status, err, client := guardCheck(t, path, now, guardLimits(now, 99, pinned), nil)
	if err != nil || client.consumeCall != 0 || status.Armed || status.State != "off" || !status.ExpiryGuard {
		t.Fatalf("status = %+v, err = %v, consumes = %d", status, err, client.consumeCall)
	}
}
