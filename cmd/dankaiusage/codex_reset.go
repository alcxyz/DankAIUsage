package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	codexResetThreshold       = 99.0
	codexResetSafetyWindow    = 10 * time.Minute
	codexResetCommandTimeout  = 10 * time.Second
	codexResetLockTimeout     = 2 * time.Second
	codexResetStateVersion    = 1
	codexResetOutcomeUnknown  = "Reset attempt outcome is unknown; it will not be tried again automatically, so check Codex usage settings, where an unused reset can be applied by hand"
	codexResetProtocolFailure = "Codex app-server reset protocol is unavailable"
	// codexResetLegacyOutcomeUnknown is the message older helpers saved; it
	// told users to re-arm, which no longer retries a tried credit.
	codexResetLegacyOutcomeUnknown = "Reset attempt outcome is unknown; arm again only to make a new explicit attempt"

	// The expiry guard's window must be wide enough that the selected refresh
	// interval and the shared usage cooldown cannot step over it entirely.
	codexResetGuardMinWindow       = 30 * time.Minute
	codexResetGuardIntervalFactor  = 3
	codexResetAttemptedCreditLimit = 64
	codexResetGuardOutcomeUnknown  = "Expiring reset outcome is unknown; this reset will not be tried again automatically"
	codexResetGuardOffMessage      = "Using resets before they expire is off"
)

var errCodexResetStateAmbiguous = errors.New("Codex reset state durability is unknown")

type codexResetState struct {
	Version        int    `json:"version"`
	Armed          bool   `json:"armed"`
	CreditID       string `json:"creditId,omitempty"`
	Title          string `json:"title,omitempty"`
	ResetType      string `json:"resetType,omitempty"`
	ExpiresAt      string `json:"expiresAt,omitempty"`
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
	State          string `json:"state"`
	Message        string `json:"message"`
	Outcome        string `json:"outcome,omitempty"`
	LastAttemptAt  string `json:"lastAttemptAt,omitempty"`
	Refreshed      bool   `json:"refreshed,omitempty"`
	// Guard is the persistent "use resets before they expire" mode. It shares
	// this file and lock with the one-shot control so the two never redeem the
	// same credit. Older files without it read as the guard being off.
	Guard codexResetGuard `json:"expiryGuard"`
}

// codexResetGuard stays on until it is turned off. The Next fields describe
// the credit it watches; the other credit fields describe its last attempt.
type codexResetGuard struct {
	On             bool                        `json:"on"`
	State          string                      `json:"state,omitempty"`
	Message        string                      `json:"message,omitempty"`
	NextCreditID   string                      `json:"nextCreditId,omitempty"`
	NextTitle      string                      `json:"nextTitle,omitempty"`
	NextExpiresAt  string                      `json:"nextExpiresAt,omitempty"`
	CreditID       string                      `json:"creditId,omitempty"`
	Title          string                      `json:"title,omitempty"`
	ExpiresAt      string                      `json:"expiresAt,omitempty"`
	IdempotencyKey string                      `json:"idempotencyKey,omitempty"`
	Outcome        string                      `json:"outcome,omitempty"`
	LastAttemptAt  string                      `json:"lastAttemptAt,omitempty"`
	Attempted      []codexResetAttemptedCredit `json:"attempted,omitempty"`
	// Unresolved keeps the last attempt's error or uncertain result visible
	// until that credit expires or another attempt starts.
	Unresolved bool `json:"unresolved,omitempty"`
}

// codexResetAttemptedCredit records a credit that either control sent to the
// consume RPC. The guard never chooses one again, whatever the outcome; the
// record is dropped once the credit is past its expiry.
type codexResetAttemptedCredit struct {
	CreditID    string `json:"creditId"`
	ExpiresAt   string `json:"expiresAt"`
	AttemptedAt string `json:"attemptedAt"`
	By          string `json:"by"`
}

type codexResetStatus struct {
	OK            bool   `json:"ok"`
	StateKnown    bool   `json:"stateKnown"`
	Armed         bool   `json:"armed"`
	CanArm        bool   `json:"canArm"`
	State         string `json:"state"`
	Message       string `json:"message"`
	CreditID      string `json:"creditId,omitempty"`
	Title         string `json:"title,omitempty"`
	ExpiresAt     string `json:"expiresAt,omitempty"`
	Outcome       string `json:"outcome,omitempty"`
	LastAttemptAt string `json:"lastAttemptAt,omitempty"`
	Refreshed     bool   `json:"refreshed,omitempty"`
	HistoryError  string `json:"historyError,omitempty"`
	Error         string `json:"error,omitempty"`

	ExpiryGuard              bool   `json:"expiryGuard"`
	ExpiryGuardState         string `json:"expiryGuardState"`
	ExpiryGuardMessage       string `json:"expiryGuardMessage"`
	ExpiryGuardWindowMinutes int    `json:"expiryGuardWindowMinutes,omitempty"`
	ExpiryGuardNextCreditID  string `json:"expiryGuardNextCreditId,omitempty"`
	ExpiryGuardNextTitle     string `json:"expiryGuardNextTitle,omitempty"`
	ExpiryGuardNextExpiresAt string `json:"expiryGuardNextExpiresAt,omitempty"`
	ExpiryGuardCreditID      string `json:"expiryGuardCreditId,omitempty"`
	ExpiryGuardTitle         string `json:"expiryGuardTitle,omitempty"`
	ExpiryGuardOutcome       string `json:"expiryGuardOutcome,omitempty"`
	ExpiryGuardLastAttemptAt string `json:"expiryGuardLastAttemptAt,omitempty"`
	ExpiryGuardError         string `json:"expiryGuardError,omitempty"`
	// ExpiryGuardUnresolved marks the message as the result of the attempt
	// named by ExpiryGuardCreditID, not of the credit now watched.
	ExpiryGuardUnresolved bool `json:"expiryGuardUnresolved,omitempty"`
	// RetryAt is set when a check could not get a fresh read because of the
	// shared usage cooldown: the time that cooldown ends. The widget retries
	// the check then, before a summary can take the fresh read (ADR-0015).
	RetryAt string `json:"retryAt,omitempty"`
}

type codexRateLimitsResult struct {
	RateLimits            codexRateLimitSnapshot            `json:"rateLimits"`
	RateLimitsByLimitID   map[string]codexRateLimitSnapshot `json:"rateLimitsByLimitId"`
	RateLimitResetCredits codexRateLimitResetCredits        `json:"rateLimitResetCredits"`
}

type codexResetClient interface {
	ReadRateLimits() (codexRateLimitsResult, error)
	ConsumeReset(creditID, idempotencyKey string) (string, error)
	Close()
}

type codexResetDeps struct {
	Now             func() time.Time
	StatePath       string
	HistoryPath     string
	RefreshPath     string
	RefreshInterval time.Duration
	InvalidateUsage func(string, time.Time, time.Duration) error
	OpenClient      func(context.Context) (codexResetClient, error)
	Timeout         time.Duration
}

func defaultCodexResetDeps() codexResetDeps {
	return codexResetDeps{
		Now:             time.Now,
		StatePath:       codexResetStatePath(),
		HistoryPath:     usageHistoryPath(),
		RefreshPath:     codexUsageCachePath(),
		RefreshInterval: usageRefreshDefaultInterval,
		InvalidateUsage: invalidateCodexUsageCache,
		OpenClient:      openCodexResetClient,
		Timeout:         codexResetCommandTimeout,
	}
}

func runCodexResetCommand(args []string) {
	fs := flag.NewFlagSet("codex-reset", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	pretty := fs.Bool("pretty", false, "pretty-print JSON")
	refreshInterval := fs.Int("refresh-interval", int(usageRefreshDefaultInterval/time.Second), "provider usage refresh interval in seconds")
	action := "status"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action = args[0]
		args = args[1:]
	}
	if err := fs.Parse(args); err != nil {
		writeCodexResetStatus(codexResetStatus{State: "error", Message: "Invalid codex-reset arguments", Error: "invalid arguments"}, false, *pretty)
		return
	}
	if fs.NArg() > 0 {
		writeCodexResetStatus(codexResetStatus{State: "error", Message: "Invalid codex-reset arguments", Error: "invalid arguments"}, false, *pretty)
		return
	}

	deps := defaultCodexResetDeps()
	deps.RefreshInterval = usageRefreshIntervalSeconds(*refreshInterval)
	status, err := runCodexResetAction(action, deps)
	writeCodexResetStatus(status, err == nil, *pretty)
}

func writeCodexResetStatus(status codexResetStatus, success, pretty bool) {
	status.OK = success
	var data []byte
	var err error
	if pretty {
		data, err = json.MarshalIndent(status, "", "  ")
	} else {
		data, err = json.Marshal(status)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "encode codex reset status")
		os.Exit(1)
	}
	fmt.Println(string(data))
	if !success {
		os.Exit(1)
	}
}

func runCodexResetAction(action string, deps codexResetDeps) (codexResetStatus, error) {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.StatePath == "" {
		deps.StatePath = codexResetStatePath()
	}
	if deps.HistoryPath == "" {
		if deps.StatePath != codexResetStatePath() {
			deps.HistoryPath = filepath.Join(filepath.Dir(deps.StatePath), "usage-history.json")
		} else {
			deps.HistoryPath = usageHistoryPath()
		}
	}
	if deps.RefreshPath == "" {
		if deps.StatePath != codexResetStatePath() {
			deps.RefreshPath = filepath.Join(filepath.Dir(deps.StatePath), "codex-usage.json")
		} else {
			deps.RefreshPath = codexUsageCachePath()
		}
	}
	deps.RefreshInterval = normalizeUsageRefreshInterval(deps.RefreshInterval)
	if deps.InvalidateUsage == nil {
		deps.InvalidateUsage = invalidateCodexUsageCache
	}
	if deps.OpenClient == nil {
		deps.OpenClient = openCodexResetClient
	}
	if deps.Timeout <= 0 {
		deps.Timeout = codexResetCommandTimeout
	}

	var state codexResetState
	var actionErr error
	// guardErr carries the expiry guard's errors, reported apart from the
	// one-shot's so that a guard problem never shows as a one-shot error.
	var guardErr error
	var historyRecord *codexResetHistoryRecord
	historyByGuard := false
	retryAt := ""
	stateKnown := false
	err := withCodexResetLock(deps.StatePath, func() error {
		// Disarm and expiry-off are recovery operations as well as ordinary
		// off toggles. Each turns off only its own control while the saved
		// state is readable, and replaces malformed or unsupported state with
		// defaults, which leaves both controls off.
		if action == "disarm" || action == "expiry-off" {
			candidate := defaultCodexResetState()
			if loaded, err := loadCodexResetState(deps.StatePath); err == nil {
				if action == "disarm" {
					candidate.Guard = loaded.Guard
				} else {
					candidate = loaded
					candidate.Guard = codexResetGuardOff(loaded.Guard)
				}
			}
			if err := saveCodexResetState(deps.StatePath, candidate); err != nil {
				return codexResetSaveError("could not save Codex reset state", err)
			}
			state = candidate
			stateKnown = true
			return nil
		}
		loaded, err := loadCodexResetState(deps.StatePath)
		if err != nil {
			return errors.New("saved Codex reset state is unreadable")
		}
		state = loaded
		stateKnown = true
		switch action {
		case "status":
			return nil
		case "arm":
			actionErr = armCodexReset(&state, deps)
			return nil
		case "expiry-on":
			guardErr = enableCodexResetGuard(&state, deps)
			return nil
		case "check":
			if !state.Armed && !state.Guard.On {
				return nil
			}
			result := checkCodexResetControls(&state, deps)
			historyRecord, historyByGuard = result.record, result.byGuard
			if !result.retryAt.IsZero() {
				retryAt = result.retryAt.UTC().Format(time.RFC3339)
			}
			actionErr, guardErr = result.oneShotErr, result.guardErr
			return nil
		default:
			actionErr = fmt.Errorf("unknown codex-reset action %q", action)
			return nil
		}
	})
	if err != nil {
		status := publicCodexResetStatus(state, deps.RefreshInterval)
		status.StateKnown = stateKnown
		if !stateKnown {
			status.CanArm = false
			status.State = "error"
			status.Message = "Could not inspect saved Codex reset state; armed state is unknown"
		}
		status.Error = err.Error()
		return status, err
	}
	status := publicCodexResetStatus(state, deps.RefreshInterval)
	status.RetryAt = retryAt
	// History uses a separate lock and is deliberately recorded only after the
	// reset-state lock is released. Failure here cannot change the reset
	// result or cause another account mutation.
	if historyRecord != nil {
		if err := recordCodexResetHistory(deps.HistoryPath, *historyRecord); err != nil {
			status.HistoryError = formatUsageHistoryError(err)
		}
	}
	// A history problem from a guard attempt belongs on the guard's row, so it
	// is not reported as the one-shot's. Like HistoryError, it does not fail
	// the command.
	if historyByGuard && status.HistoryError != "" {
		status.ExpiryGuardError = status.HistoryError
		status.HistoryError = ""
	}
	if actionErr != nil {
		status.Error = actionErr.Error()
	}
	if guardErr != nil {
		status.ExpiryGuardError = strings.TrimSpace(guardErr.Error() + "\n" + status.ExpiryGuardError)
	}
	if errors.Is(actionErr, errCodexResetStateAmbiguous) || errors.Is(guardErr, errCodexResetStateAmbiguous) {
		status.StateKnown = false
		status.CanArm = false
		status.State = "error"
		status.Message = "Could not confirm durable Codex reset state; armed state is unknown"
	}
	if actionErr != nil {
		return status, actionErr
	}
	return status, guardErr
}

func armCodexReset(state *codexResetState, deps codexResetDeps) error {
	if state.Armed {
		return errors.New("automatic Codex reset is already armed")
	}
	limits, refresh, client, err := readCodexLimitsForReset(deps, false)
	if client != nil {
		defer client.Close()
	}
	if err != nil {
		return err
	}
	if refresh.Stale {
		return errors.New("Codex limits are stale; wait for the next usage refresh before arming")
	}
	now := deps.Now()
	// Arming never pins a credit either control already tried; an uncertain
	// one can still be used by hand from Codex's usage settings.
	credit, ok := selectCodexResetCreditExcluding(limits.RateLimitResetCredits, now, codexResetAttemptedSet(pruneCodexResetAttempts(state.Guard.Attempted, now)))
	if !ok {
		candidate := defaultCodexResetState()
		candidate.Guard = state.Guard
		candidate.Message = "No eligible earned Codex reset credit is available"
		if err := saveCodexResetState(deps.StatePath, candidate); err != nil {
			return codexResetSaveError("could not save Codex reset state", err)
		}
		*state = candidate
		return errors.New("no eligible earned reset credit")
	}
	key, err := newUUID()
	if err != nil {
		return errors.New("could not create reset attempt identifier")
	}
	candidate := codexResetState{
		Version:        codexResetStateVersion,
		Armed:          true,
		CreditID:       credit.ID,
		Title:          firstNonEmpty(credit.Title, "Usage reset"),
		ResetType:      credit.ResetType,
		ExpiresAt:      time.Unix(credit.ExpiresAt, 0).UTC().Format(time.RFC3339),
		IdempotencyKey: key,
		State:          "armed",
		Message:        "Automatic Codex reset is armed",
		Guard:          state.Guard,
	}
	if err := saveCodexResetState(deps.StatePath, candidate); err != nil {
		return codexResetSaveError("could not save Codex reset state", err)
	}
	*state = candidate
	return nil
}

// checkCodexResetControls runs one check for both controls under the state
// lock. The one-shot runs first and unchanged; the guard runs only when the
// one-shot made no attempt, so a check sends at most one consume RPC. Both
// share one fresh limits read.
// It reports the one-shot's and the guard's errors separately.
func checkCodexResetControls(state *codexResetState, deps codexResetDeps) (result codexResetCheckResult) {
	fresh := &codexResetFreshRead{deps: deps}
	defer fresh.close()
	defer func() {
		if fresh.done && errors.Is(fresh.err, errUsageRefreshCoolingDown) {
			result.retryAt = fresh.info.NextAttemptAt
		}
	}()
	if state.Armed {
		record, attempted, err := checkCodexReset(state, deps, fresh)
		result.record, result.oneShotErr = record, err
		if attempted || errors.Is(err, errCodexResetStateAmbiguous) {
			return result
		}
	}
	if !state.Guard.On {
		return result
	}
	record, err := checkCodexResetGuard(state, deps, fresh)
	result.guardErr = err
	if record != nil {
		result.record, result.byGuard = record, true
	}
	return result
}

// codexResetCheckResult is one check's outcome: the history record of the
// attempt it made, if any, which control made it, and each control's error.
// retryAt is when the shared cooldown that kept this check from a fresh
// read ends, if it did.
type codexResetCheckResult struct {
	record     *codexResetHistoryRecord
	byGuard    bool
	oneShotErr error
	guardErr   error
	retryAt    time.Time
}

// codexResetFreshRead reads fresh limits at most once per check, so the
// one-shot and the guard decide from the same provider response.
type codexResetFreshRead struct {
	deps   codexResetDeps
	info   usageRefreshInfo
	done   bool
	limits codexRateLimitsResult
	client codexResetClient
	now    time.Time
	err    error
}

func (fresh *codexResetFreshRead) get() (codexRateLimitsResult, codexResetClient, time.Time, error) {
	if !fresh.done {
		fresh.done = true
		fresh.limits, fresh.info, fresh.client, fresh.err = readCodexLimitsForReset(fresh.deps, true)
		// The app-server read can take long enough to cross a reset or credit
		// expiry boundary. All eligibility decisions use a clock sample taken
		// after that fresh response arrives.
		fresh.now = fresh.deps.Now()
	}
	return fresh.limits, fresh.client, fresh.now, fresh.err
}

func (fresh *codexResetFreshRead) close() {
	if fresh.client != nil {
		fresh.client.Close()
		fresh.client = nil
	}
}

// checkCodexReset runs the one-shot control. attempted reports whether it
// persisted an attempt this check, whatever the outcome.
func checkCodexReset(state *codexResetState, deps codexResetDeps, fresh *codexResetFreshRead) (*codexResetHistoryRecord, bool, error) {
	now := deps.Now()
	// The guard may have tried the pinned credit after its expiry changed.
	// A credit either control tried is never sent again, so the one-shot
	// turns off instead of making a second attempt with its own key.
	for _, attempt := range state.Guard.Attempted {
		if attempt.CreditID == state.CreditID && attempt.By == "expiryGuard" {
			candidate := *state
			candidate.Armed = false
			candidate.State = "off"
			candidate.Message = "The armed reset was already tried by Use resets before they expire; automatic reset is off"
			if err := saveCodexResetState(deps.StatePath, candidate); err != nil {
				return nil, false, codexResetSaveError("could not save Codex reset state", err)
			}
			*state = candidate
			return nil, false, nil
		}
	}
	expiresAt, err := time.Parse(time.RFC3339, state.ExpiresAt)
	if err != nil || !expiresAt.After(now) {
		candidate := *state
		candidate.Armed = false
		candidate.State = "off"
		candidate.Message = "The armed Codex reset credit expired without being used"
		if err := saveCodexResetState(deps.StatePath, candidate); err != nil {
			return nil, false, codexResetSaveError("could not save Codex reset state", err)
		}
		*state = candidate
		return nil, false, errors.New("armed reset credit expired")
	}

	limits, client, readNow, err := fresh.get()
	if errors.Is(err, errUsageRefreshCoolingDown) {
		candidate := *state
		candidate.State = "waiting"
		candidate.Message = "Waiting for the next fresh Codex usage check"
		if saveErr := saveCodexResetState(deps.StatePath, candidate); saveErr != nil {
			return nil, false, codexResetSaveError("could not save Codex reset state", saveErr)
		}
		*state = candidate
		return nil, false, nil
	}
	if err != nil {
		candidate := *state
		candidate.State = "error"
		candidate.Message = "Could not refresh Codex limits; the reset remains armed"
		if saveCodexResetState(deps.StatePath, candidate) == nil {
			*state = candidate
		}
		return nil, false, err
	}
	now = readNow
	credit, ok := matchingCodexResetCredit(limits.RateLimitResetCredits, *state, now)
	if !ok {
		candidate := *state
		candidate.State = "waiting"
		candidate.Message = "The armed reset credit is not currently available; no other credit will be substituted"
		if err := saveCodexResetState(deps.StatePath, candidate); err != nil {
			return nil, false, codexResetSaveError("could not save Codex reset state", err)
		}
		*state = candidate
		return nil, false, nil
	}
	// With the expiry guard on, the one-shot's pinned credit gets the guard's
	// wider expiry window too, since the guard leaves that credit to it.
	expiryWindow := codexResetSafetyWindow
	if state.Guard.On {
		expiryWindow = codexResetGuardWindow(deps.RefreshInterval)
	}
	trigger, reason := shouldConsumeCodexReset(limits, credit, now, expiryWindow)
	if !trigger {
		candidate := *state
		candidate.State = "waiting"
		candidate.Message = reason
		if err := saveCodexResetState(deps.StatePath, candidate); err != nil {
			return nil, false, codexResetSaveError("could not save Codex reset state", err)
		}
		*state = candidate
		return nil, false, nil
	}

	// Persist the one-shot transition before sending the mutating RPC. A crash,
	// timeout, or protocol error after this point can never cause an automatic
	// retry from another widget or helper process.
	candidate := *state
	candidate.Armed = false
	candidate.State = "attempted"
	candidate.Message = codexResetOutcomeUnknown
	candidate.Outcome = ""
	candidate.LastAttemptAt = now.UTC().Format(time.RFC3339)
	candidate.Refreshed = false
	candidate.Guard.Attempted = appendCodexResetAttempt(state.Guard.Attempted, credit, now, "oneShot")
	if err := saveCodexResetState(deps.StatePath, candidate); err != nil {
		return nil, false, codexResetSaveError("could not persist one-shot reset state", err)
	}
	*state = candidate
	historyRecord := &codexResetHistoryRecord{ObservedAt: now, BeforeObservedAt: now, Before: limits}
	if err := deps.InvalidateUsage(deps.RefreshPath, now, deps.RefreshInterval); err != nil {
		candidate = *state
		candidate.State = "error"
		candidate.Message = "Automatic reset stopped before redemption because the usage cache could not be invalidated"
		if saveCodexResetState(deps.StatePath, candidate) == nil {
			*state = candidate
		}
		return nil, true, errors.New("automatic reset stopped because the Codex usage cache could not be invalidated")
	}

	outcome, consumeErr := client.ConsumeReset(state.CreditID, state.IdempotencyKey)
	if consumeErr != nil {
		historyRecord.ObservedAt = deps.Now()
		candidate := *state
		candidate.State = "error"
		candidate.Message = codexResetOutcomeUnknown
		if saveCodexResetState(deps.StatePath, candidate) == nil {
			*state = candidate
		}
		return historyRecord, true, errors.New(safeCodexResetError(consumeErr))
	}
	historyRecord.Outcome = outcome
	candidate = *state
	candidate.Outcome = outcome
	switch outcome {
	case "reset":
		candidate.State = "completed"
		candidate.Message = "Codex limits were reset; automatic reset is off"
	case "alreadyRedeemed":
		candidate.State = "completed"
		candidate.Message = "This reset attempt was already redeemed; automatic reset is off"
	case "nothingToReset":
		candidate.State = "completed"
		candidate.Message = "Codex reported nothing eligible to reset; automatic reset is off"
	case "noCredit":
		candidate.State = "completed"
		candidate.Message = "Codex reported no earned reset credit; automatic reset is off"
	default:
		historyRecord.ObservedAt = deps.Now()
		candidate.State = "error"
		candidate.Message = codexResetOutcomeUnknown
		candidate.Outcome = ""
		if saveCodexResetState(deps.StatePath, candidate) == nil {
			*state = candidate
		}
		return historyRecord, true, errors.New(codexResetProtocolFailure)
	}
	if err := saveCodexResetState(deps.StatePath, candidate); err != nil {
		historyRecord.ObservedAt = deps.Now()
		return historyRecord, true, codexResetSaveError("could not save reset outcome", err)
	}
	*state = candidate

	historyRecord.ObservedAt = deps.Now()
	if outcome == "nothingToReset" || outcome == "noCredit" {
		return historyRecord, true, errors.New("Codex did not apply the earned reset")
	}
	return historyRecord, true, nil
}

func enableCodexResetGuard(state *codexResetState, deps codexResetDeps) error {
	if state.Guard.On {
		return nil
	}
	candidate := *state
	candidate.Guard.On = true
	candidate.Guard.Unresolved = false
	candidate.Guard.State = "watching"
	candidate.Guard.Message = "Watching for earned resets about to expire"
	candidate.Guard.NextCreditID = ""
	candidate.Guard.NextTitle = ""
	candidate.Guard.NextExpiresAt = ""
	if err := saveCodexResetState(deps.StatePath, candidate); err != nil {
		return codexResetSaveError("could not save Codex reset state", err)
	}
	*state = candidate
	return nil
}

func codexResetGuardOff(guard codexResetGuard) codexResetGuard {
	guard.On = false
	guard.Unresolved = false
	guard.State = "off"
	guard.Message = codexResetGuardOffMessage
	guard.NextCreditID = ""
	guard.NextTitle = ""
	guard.NextExpiresAt = ""
	return guard
}

// codexResetGuardWindow is how long before a credit's expiry the guard may use
// it: at least 30 minutes, and three refresh intervals so that neither the
// selected interval nor the shared cooldown can skip the whole window.
func codexResetGuardWindow(refreshInterval time.Duration) time.Duration {
	window := codexResetGuardIntervalFactor * normalizeUsageRefreshInterval(refreshInterval)
	if window < codexResetGuardMinWindow {
		window = codexResetGuardMinWindow
	}
	return window
}

// checkCodexResetGuard runs the persistent expiry guard. It never uses the 99%
// trigger: it spends the earliest-expiring credit it may use only inside the
// guard window and only while the general allowance has live usage.
func checkCodexResetGuard(state *codexResetState, deps codexResetDeps, fresh *codexResetFreshRead) (*codexResetHistoryRecord, error) {
	limits, client, now, err := fresh.get()
	if errors.Is(err, errUsageRefreshCoolingDown) {
		candidate := *state
		setCodexResetGuardStatus(&candidate.Guard, "waiting", "Waiting for the next fresh Codex usage check", now)
		if saveErr := saveCodexResetState(deps.StatePath, candidate); saveErr != nil {
			return nil, codexResetSaveError("could not save Codex reset state", saveErr)
		}
		*state = candidate
		return nil, nil
	}
	if err != nil {
		candidate := *state
		setCodexResetGuardStatus(&candidate.Guard, "error", "Could not refresh Codex limits; still watching for expiring resets", now)
		if saveCodexResetState(deps.StatePath, candidate) == nil {
			*state = candidate
		}
		return nil, err
	}

	candidate := *state
	candidate.Guard.Attempted = pruneCodexResetAttempts(state.Guard.Attempted, now)
	skip := codexResetAttemptedSet(candidate.Guard.Attempted)
	// A credit pinned by the armed one-shot belongs to that control while the
	// one-shot can still use it, that is while its ID and expiry still match.
	if state.Armed && state.CreditID != "" {
		if _, ok := matchingCodexResetCredit(limits.RateLimitResetCredits, *state, now); ok {
			skip[state.CreditID] = true
		}
	}
	credit, ok := selectCodexResetCreditExcluding(limits.RateLimitResetCredits, now, skip)
	if !ok {
		candidate.Guard.NextCreditID = ""
		candidate.Guard.NextTitle = ""
		candidate.Guard.NextExpiresAt = ""
		setCodexResetGuardStatus(&candidate.Guard, "watching", "No earned reset is waiting to be used before it expires", now)
		if err := saveCodexResetState(deps.StatePath, candidate); err != nil {
			return nil, codexResetSaveError("could not save Codex reset state", err)
		}
		*state = candidate
		return nil, nil
	}
	title := firstNonEmpty(credit.Title, "Usage reset")
	expiresAt := time.Unix(credit.ExpiresAt, 0).UTC().Format(time.RFC3339)
	candidate.Guard.NextCreditID = credit.ID
	candidate.Guard.NextTitle = title
	candidate.Guard.NextExpiresAt = expiresAt
	trigger, reason := shouldUseExpiringCodexReset(limits, credit, now, codexResetGuardWindow(deps.RefreshInterval))
	if !trigger {
		setCodexResetGuardStatus(&candidate.Guard, "watching", reason, now)
		if err := saveCodexResetState(deps.StatePath, candidate); err != nil {
			return nil, codexResetSaveError("could not save Codex reset state", err)
		}
		*state = candidate
		return nil, nil
	}

	key, err := newUUID()
	if err != nil {
		return nil, errors.New("could not create reset attempt identifier")
	}
	// Persist the attempt, pinned to this credit and key, before sending the
	// mutating RPC. A crash, timeout, or protocol error after this point can
	// never lead to an automatic second attempt on the same credit.
	candidate.Guard.State = "attempted"
	candidate.Guard.Message = codexResetGuardOutcomeUnknown
	candidate.Guard.CreditID = credit.ID
	candidate.Guard.Title = title
	candidate.Guard.ExpiresAt = expiresAt
	candidate.Guard.IdempotencyKey = key
	candidate.Guard.Outcome = ""
	candidate.Guard.LastAttemptAt = now.UTC().Format(time.RFC3339)
	candidate.Guard.Unresolved = true
	candidate.Guard.Attempted = appendCodexResetAttempt(candidate.Guard.Attempted, credit, now, "expiryGuard")
	if err := saveCodexResetState(deps.StatePath, candidate); err != nil {
		return nil, codexResetSaveError("could not persist reset attempt", err)
	}
	*state = candidate
	historyRecord := &codexResetHistoryRecord{ObservedAt: now, BeforeObservedAt: now, Before: limits}
	if err := deps.InvalidateUsage(deps.RefreshPath, now, deps.RefreshInterval); err != nil {
		candidate = *state
		candidate.Guard.State = "error"
		candidate.Guard.Message = "Expiring reset stopped before redemption because the usage cache could not be invalidated; it will not be tried again"
		if saveCodexResetState(deps.StatePath, candidate) == nil {
			*state = candidate
		}
		return nil, errors.New("expiring reset stopped because the Codex usage cache could not be invalidated")
	}

	outcome, consumeErr := client.ConsumeReset(credit.ID, key)
	if consumeErr != nil {
		historyRecord.ObservedAt = deps.Now()
		candidate = *state
		candidate.Guard.State = "error"
		if saveCodexResetState(deps.StatePath, candidate) == nil {
			*state = candidate
		}
		return historyRecord, errors.New(safeCodexResetError(consumeErr))
	}
	historyRecord.Outcome = outcome
	candidate = *state
	candidate.Guard.Outcome = outcome
	candidate.Guard.State = "completed"
	switch outcome {
	case "reset":
		candidate.Guard.Unresolved = false
		candidate.Guard.Message = "Used an expiring Codex reset; still watching later resets"
	case "alreadyRedeemed":
		candidate.Guard.Unresolved = false
		candidate.Guard.Message = "This expiring reset was already redeemed; still watching later resets"
	case "nothingToReset":
		candidate.Guard.Message = "Codex reported nothing eligible to reset; this reset will not be tried again"
	case "noCredit":
		candidate.Guard.Message = "Codex reported no earned reset credit; this reset will not be tried again"
	default:
		historyRecord.ObservedAt = deps.Now()
		candidate.Guard.State = "error"
		candidate.Guard.Message = codexResetGuardOutcomeUnknown
		candidate.Guard.Outcome = ""
		if saveCodexResetState(deps.StatePath, candidate) == nil {
			*state = candidate
		}
		return historyRecord, errors.New(codexResetProtocolFailure)
	}
	if err := saveCodexResetState(deps.StatePath, candidate); err != nil {
		historyRecord.ObservedAt = deps.Now()
		return historyRecord, codexResetSaveError("could not save reset outcome", err)
	}
	*state = candidate

	historyRecord.ObservedAt = deps.Now()
	if outcome == "nothingToReset" || outcome == "noCredit" {
		return historyRecord, errors.New("Codex did not apply the earned reset")
	}
	return historyRecord, nil
}

// setCodexResetGuardStatus sets the guard's ordinary state and message, unless
// the last attempt's error or uncertain result is unresolved and its credit
// has not expired yet: then that result stays visible.
func setCodexResetGuardStatus(guard *codexResetGuard, state, message string, now time.Time) {
	if guard.Unresolved {
		expiresAt, err := time.Parse(time.RFC3339, guard.ExpiresAt)
		if err == nil && expiresAt.After(now) {
			return
		}
		guard.Unresolved = false
	}
	guard.State = state
	guard.Message = message
}

func appendCodexResetAttempt(attempts []codexResetAttemptedCredit, credit codexRateLimitResetCredit, now time.Time, by string) []codexResetAttemptedCredit {
	updated := make([]codexResetAttemptedCredit, 0, len(attempts)+1)
	updated = append(updated, attempts...)
	updated = append(updated, codexResetAttemptedCredit{
		CreditID:    credit.ID,
		ExpiresAt:   time.Unix(credit.ExpiresAt, 0).UTC().Format(time.RFC3339),
		AttemptedAt: now.UTC().Format(time.RFC3339),
		By:          by,
	})
	if len(updated) > codexResetAttemptedCreditLimit {
		updated = updated[len(updated)-codexResetAttemptedCreditLimit:]
	}
	return updated
}

// pruneCodexResetAttempts drops records for credits past their expiry; such a
// credit can no longer be selected, so forgetting it cannot cause a retry.
func pruneCodexResetAttempts(attempts []codexResetAttemptedCredit, now time.Time) []codexResetAttemptedCredit {
	var kept []codexResetAttemptedCredit
	for _, attempt := range attempts {
		expiresAt, err := time.Parse(time.RFC3339, attempt.ExpiresAt)
		if err == nil && !expiresAt.After(now) {
			continue
		}
		kept = append(kept, attempt)
	}
	return kept
}

func readCodexLimitsForReset(deps codexResetDeps, requireFresh bool) (codexRateLimitsResult, usageRefreshInfo, codexResetClient, error) {
	var client codexResetClient
	limits, refresh, err := collectCachedCodexRateLimitsWithClock(deps.RefreshPath, deps.RefreshInterval, requireFresh, func() (codexRateLimitsResult, error) {
		ctx, cancel := context.WithTimeout(context.Background(), deps.Timeout)
		opened, openErr := deps.OpenClient(ctx)
		if openErr != nil {
			cancel()
			return codexRateLimitsResult{}, errors.New(codexResetProtocolFailure)
		}
		client = &cancelingCodexResetClient{codexResetClient: opened, cancel: cancel}
		read, readErr := client.ReadRateLimits()
		if readErr != nil {
			client.Close()
			client = nil
			return codexRateLimitsResult{}, errors.New(safeCodexResetError(readErr))
		}
		return read, nil
	}, deps.Now)
	if err != nil && client != nil {
		client.Close()
		client = nil
	}
	return limits, refresh, client, err
}

type cancelingCodexResetClient struct {
	codexResetClient
	cancel context.CancelFunc
}

func (client *cancelingCodexResetClient) Close() {
	client.codexResetClient.Close()
	client.cancel()
}

func selectCodexResetCredit(credits codexRateLimitResetCredits, now time.Time) (codexRateLimitResetCredit, bool) {
	return selectCodexResetCreditExcluding(credits, now, nil)
}

// selectCodexResetCreditExcluding picks the earliest-expiring eligible credit
// whose ID is not in skip.
func selectCodexResetCreditExcluding(credits codexRateLimitResetCredits, now time.Time, skip map[string]bool) (codexRateLimitResetCredit, bool) {
	if credits.AvailableCount <= 0 {
		return codexRateLimitResetCredit{}, false
	}
	var selected codexRateLimitResetCredit
	for _, credit := range credits.Credits {
		if credit.ID == "" || credit.ResetType != "codexRateLimits" || credit.Status != "available" || credit.ExpiresAt <= 0 || skip[credit.ID] {
			continue
		}
		expiresAt := time.Unix(credit.ExpiresAt, 0)
		if !expiresAt.After(now) {
			continue
		}
		if selected.ID == "" || credit.ExpiresAt < selected.ExpiresAt || (credit.ExpiresAt == selected.ExpiresAt && credit.ID < selected.ID) {
			selected = credit
		}
	}
	return selected, selected.ID != ""
}

func matchingCodexResetCredit(credits codexRateLimitResetCredits, state codexResetState, now time.Time) (codexRateLimitResetCredit, bool) {
	if credits.AvailableCount <= 0 {
		return codexRateLimitResetCredit{}, false
	}
	wantExpiry, err := time.Parse(time.RFC3339, state.ExpiresAt)
	if err != nil || !wantExpiry.After(now) {
		return codexRateLimitResetCredit{}, false
	}
	for _, credit := range credits.Credits {
		if credit.ID != state.CreditID || credit.ResetType != state.ResetType || credit.ResetType != "codexRateLimits" || credit.Status != "available" {
			continue
		}
		expiresAt := time.Unix(credit.ExpiresAt, 0).UTC()
		if credit.ExpiresAt > 0 && expiresAt.Equal(wantExpiry.UTC()) && expiresAt.After(now) {
			return credit, true
		}
	}
	return codexRateLimitResetCredit{}, false
}

// shouldConsumeCodexReset is the one-shot's trigger. expiryWindow is how close
// to the credit's expiry the fallback may fire.
func shouldConsumeCodexReset(limits codexRateLimitsResult, credit codexRateLimitResetCredit, now time.Time, expiryWindow time.Duration) (bool, string) {
	windows, reason := generalCodexResetWindows(limits)
	if len(windows) == 0 {
		return false, reason
	}
	hasLiveUsage := codexWindowsHaveLiveUsage(windows, now)
	creditExpiresAt := time.Unix(credit.ExpiresAt, 0)
	if creditExpiresAt.After(now) && !creditExpiresAt.After(now.Add(expiryWindow)) && hasLiveUsage {
		return true, "Earned reset credit is near expiry"
	}
	for _, window := range windows {
		if window == nil || window.UsedPercent < codexResetThreshold || window.ResetsAt == nil || *window.ResetsAt <= 0 {
			continue
		}
		if time.Unix(*window.ResetsAt, 0).After(now.Add(codexResetSafetyWindow)) {
			return true, "General Codex allowance reached the reset threshold"
		}
	}
	return false, "Waiting for 99% general Codex usage or the credit-expiry safety window"
}

// shouldUseExpiringCodexReset is the expiry guard's trigger. Unlike the
// one-shot it has no usage threshold: it fires only when the credit expires
// within window and the general allowance has live usage to reset.
func shouldUseExpiringCodexReset(limits codexRateLimitsResult, credit codexRateLimitResetCredit, now time.Time, window time.Duration) (bool, string) {
	creditExpiresAt := time.Unix(credit.ExpiresAt, 0)
	if !creditExpiresAt.After(now) {
		return false, "The earned reset has expired"
	}
	if creditExpiresAt.After(now.Add(window)) {
		return false, "Waiting until the earned reset is about to expire"
	}
	windows, reason := generalCodexResetWindows(limits)
	if len(windows) == 0 {
		return false, reason
	}
	if !codexWindowsHaveLiveUsage(windows, now) {
		return false, "The earned reset is about to expire, but general Codex usage has nothing to reset"
	}
	return true, "Earned reset credit is about to expire"
}

// generalCodexResetWindows returns the general allowance's five-hour and
// weekly windows, as in the summary: a window of another length is ignored
// and must not spend a reset. Spark limits are never general.
func generalCodexResetWindows(limits codexRateLimitsResult) ([]*codexRateLimitWindow, string) {
	snapshot, ok := generalCodexRateLimitSnapshot(limits)
	if !ok {
		return nil, "Waiting for the general Codex allowance"
	}
	var windows []*codexRateLimitWindow
	for _, window := range []*codexRateLimitWindow{snapshot.Primary, snapshot.Secondary} {
		if window != nil && codexWindowKind(window) != "" {
			windows = append(windows, window)
		}
	}
	if len(windows) == 0 {
		return nil, "Waiting for the weekly Codex allowance"
	}
	return windows, ""
}

// codexWindowsHaveLiveUsage reports usage in a window whose natural reset time
// is known and still in the future. Unknown or stale reset times do not count.
func codexWindowsHaveLiveUsage(windows []*codexRateLimitWindow, now time.Time) bool {
	for _, window := range windows {
		if window != nil && window.UsedPercent > 0 && window.ResetsAt != nil && *window.ResetsAt > 0 && time.Unix(*window.ResetsAt, 0).After(now) {
			return true
		}
	}
	return false
}

func generalCodexRateLimitSnapshot(limits codexRateLimitsResult) (codexRateLimitSnapshot, bool) {
	if snapshot, ok := limits.RateLimitsByLimitID["codex"]; ok && codexSnapshotHasWindow(snapshot) {
		return snapshot, true
	}
	for _, snapshot := range limits.RateLimitsByLimitID {
		if snapshot.LimitID == "codex" && codexSnapshotHasWindow(snapshot) {
			return snapshot, true
		}
	}
	snapshot := limits.RateLimits
	id := strings.ToLower(snapshot.LimitID)
	name := strings.ToLower(snapshot.LimitName)
	if codexSnapshotHasWindow(snapshot) && (id == "" || id == "codex") && !strings.Contains(id, "spark") && !strings.Contains(name, "spark") {
		return snapshot, true
	}
	return codexRateLimitSnapshot{}, false
}

func codexSnapshotHasWindow(snapshot codexRateLimitSnapshot) bool {
	return snapshot.Primary != nil || snapshot.Secondary != nil
}

func defaultCodexResetState() codexResetState {
	return codexResetState{
		Version: codexResetStateVersion,
		State:   "off",
		Message: "Automatic Codex reset is off",
	}
}

func publicCodexResetStatus(state codexResetState, refreshInterval time.Duration) codexResetStatus {
	if state.State == "" {
		state = defaultCodexResetState()
	}
	status := codexResetStatus{
		StateKnown:    true,
		Armed:         state.Armed,
		CanArm:        !state.Armed,
		State:         state.State,
		Message:       state.Message,
		CreditID:      state.CreditID,
		Title:         state.Title,
		ExpiresAt:     state.ExpiresAt,
		Outcome:       state.Outcome,
		LastAttemptAt: state.LastAttemptAt,
		Refreshed:     state.Refreshed,

		ExpiryGuard:              state.Guard.On,
		ExpiryGuardState:         firstNonEmpty(state.Guard.State, "off"),
		ExpiryGuardMessage:       firstNonEmpty(state.Guard.Message, codexResetGuardOffMessage),
		ExpiryGuardCreditID:      state.Guard.CreditID,
		ExpiryGuardTitle:         state.Guard.Title,
		ExpiryGuardOutcome:       state.Guard.Outcome,
		ExpiryGuardLastAttemptAt: state.Guard.LastAttemptAt,
		ExpiryGuardUnresolved:    state.Guard.Unresolved,
	}
	if state.Guard.On {
		status.ExpiryGuardWindowMinutes = int(codexResetGuardWindow(refreshInterval) / time.Minute)
		status.ExpiryGuardNextCreditID = state.Guard.NextCreditID
		status.ExpiryGuardNextTitle = state.Guard.NextTitle
		status.ExpiryGuardNextExpiresAt = state.Guard.NextExpiresAt
	}
	return status
}

func codexResetStatePath() string {
	return filepath.Join(pluginStateDir(), "codex-reset.json")
}

func withCodexResetLock(path string, fn func() error) error {
	return withCodexResetLockTimeout(path, codexResetLockTimeout, fn)
}

func withCodexResetLockTimeout(path string, timeout time.Duration, fn func() error) error {
	return withStateFileLock(path, timeout, "Codex reset state", fn)
}

func loadCodexResetState(path string) (codexResetState, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return defaultCodexResetState(), nil
	}
	if err != nil {
		return codexResetState{}, err
	}
	var state codexResetState
	if err := json.Unmarshal(data, &state); err != nil {
		return codexResetState{}, err
	}
	if state.Version != codexResetStateVersion || state.State == "" {
		return codexResetState{}, errors.New("unsupported Codex reset state")
	}
	if state.Armed && (state.CreditID == "" || state.IdempotencyKey == "" || state.ExpiresAt == "" || state.ResetType != "codexRateLimits") {
		return codexResetState{}, errors.New("incomplete Codex reset state")
	}
	// A damaged attempt record could let the guard retry a credit, so it makes
	// the whole state unreadable until an off action recovers it.
	for _, attempt := range state.Guard.Attempted {
		if attempt.CreditID == "" {
			return codexResetState{}, errors.New("incomplete Codex reset attempt record")
		}
		if _, err := time.Parse(time.RFC3339, attempt.ExpiresAt); err != nil {
			return codexResetState{}, errors.New("incomplete Codex reset attempt record")
		}
	}
	migrateCodexResetOneShotAttempt(&state)
	if state.Message == codexResetLegacyOutcomeUnknown {
		state.Message = codexResetOutcomeUnknown
	}
	return state, nil
}

// migrateCodexResetOneShotAttempt adds a one-shot attempt saved before the
// attempt list existed, which left only the one-shot's own record, to the
// list, so that every control reads tried credits from one place. Any later
// save keeps it, and disarm carries the list over.
func migrateCodexResetOneShotAttempt(state *codexResetState) {
	if state.Armed || state.CreditID == "" || state.LastAttemptAt == "" {
		return
	}
	if _, err := time.Parse(time.RFC3339, state.ExpiresAt); err != nil {
		return
	}
	for _, attempt := range state.Guard.Attempted {
		if attempt.CreditID == state.CreditID {
			return
		}
	}
	state.Guard.Attempted = append(state.Guard.Attempted, codexResetAttemptedCredit{
		CreditID:    state.CreditID,
		ExpiresAt:   state.ExpiresAt,
		AttemptedAt: state.LastAttemptAt,
		By:          "oneShot",
	})
}

// codexResetAttemptedSet returns the IDs of credits either control has sent to
// the consume RPC, so that neither selects one of them again.
func codexResetAttemptedSet(attempts []codexResetAttemptedCredit) map[string]bool {
	set := make(map[string]bool, len(attempts)+1)
	for _, attempt := range attempts {
		set[attempt.CreditID] = true
	}
	return set
}

func saveCodexResetState(path string, state codexResetState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	removeStaleStateTemps(dir, ".codex-reset-*.tmp", time.Now())
	tmp, err := os.CreateTemp(dir, ".codex-reset-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	removeTemp := true
	defer func() {
		if removeTemp {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	removeTemp = false
	directory, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("%w: open state directory", errCodexResetStateAmbiguous)
	}
	if err := directory.Sync(); err != nil {
		_ = directory.Close()
		return fmt.Errorf("%w: sync state directory", errCodexResetStateAmbiguous)
	}
	if err := directory.Close(); err != nil {
		return fmt.Errorf("%w: close state directory", errCodexResetStateAmbiguous)
	}
	return nil
}

func codexResetSaveError(message string, err error) error {
	if errors.Is(err, errCodexResetStateAmbiguous) {
		return fmt.Errorf("%s: %w", message, errCodexResetStateAmbiguous)
	}
	return errors.New(message)
}

func newUUID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	value[6] = (value[6] & 0x0f) | 0x40
	value[8] = (value[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		value[0:4], value[4:6], value[6:8], value[8:10], value[10:16]), nil
}

type codexAppServerClient struct {
	ctx     context.Context
	cancel  context.CancelFunc
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	scanner *bufio.Scanner
	nextID  int
}

func openCodexResetClient(ctx context.Context) (codexResetClient, error) {
	path, err := exec.LookPath("codex")
	if err != nil {
		return nil, err
	}
	return newCodexAppServerClient(ctx, path, "app-server", "--listen", "stdio://", "--analytics-default-enabled")
}

func newCodexAppServerClient(parent context.Context, command string, args ...string) (*codexAppServerClient, error) {
	ctx, cancel := context.WithCancel(parent)
	cmd := exec.CommandContext(ctx, command, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	client := &codexAppServerClient{
		ctx:     ctx,
		cancel:  cancel,
		cmd:     cmd,
		stdin:   stdin,
		scanner: bufio.NewScanner(stdout),
		nextID:  1,
	}
	client.scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var initialized map[string]any
	if err := client.call("initialize", map[string]any{
		"clientInfo":   map[string]string{"name": "dankaiusage", "title": "DankAIUsage", "version": buildVersion()},
		"capabilities": nil,
	}, &initialized); err != nil {
		client.Close()
		return nil, err
	}
	return client, nil
}

func (client *codexAppServerClient) ReadRateLimits() (codexRateLimitsResult, error) {
	var result codexRateLimitsResult
	err := client.call("account/rateLimits/read", nil, &result)
	return result, err
}

func (client *codexAppServerClient) ConsumeReset(creditID, idempotencyKey string) (string, error) {
	var result struct {
		Outcome string `json:"outcome"`
	}
	err := client.call("account/rateLimitResetCredit/consume", map[string]string{
		"creditId":       creditID,
		"idempotencyKey": idempotencyKey,
	}, &result)
	if err != nil {
		return "", err
	}
	return result.Outcome, nil
}

func (client *codexAppServerClient) call(method string, params any, result any) error {
	client.nextID++
	id := client.nextID
	request := struct {
		ID     int    `json:"id"`
		Method string `json:"method"`
		Params any    `json:"params"`
	}{ID: id, Method: method, Params: params}
	data, err := json.Marshal(request)
	if err != nil {
		return err
	}
	if _, err := client.stdin.Write(append(data, '\n')); err != nil {
		return err
	}
	for client.scanner.Scan() {
		var envelope struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(client.scanner.Bytes(), &envelope); err != nil || envelope.ID != id {
			continue
		}
		if len(envelope.Error) > 0 && string(envelope.Error) != "null" {
			var rpcErr struct {
				Code int `json:"code"`
			}
			_ = json.Unmarshal(envelope.Error, &rpcErr)
			return codexRPCError{Code: rpcErr.Code}
		}
		if len(envelope.Result) == 0 {
			return errors.New("missing app-server result")
		}
		if err := json.Unmarshal(envelope.Result, result); err != nil {
			return errors.New("invalid app-server result")
		}
		return nil
	}
	if client.ctx.Err() != nil {
		return client.ctx.Err()
	}
	if err := client.scanner.Err(); err != nil {
		return err
	}
	return errors.New("app-server closed without a response")
}

func (client *codexAppServerClient) Close() {
	_ = client.stdin.Close()
	client.cancel()
	_ = client.cmd.Wait()
}

type codexRPCError struct {
	Code int
}

func (err codexRPCError) Error() string {
	return fmt.Sprintf("Codex app-server RPC error %d", err.Code)
}

func safeCodexResetError(err error) string {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "Codex app-server reset request timed out"
	}
	var rpcErr codexRPCError
	if errors.As(err, &rpcErr) {
		return codexResetProtocolFailure
	}
	return codexResetProtocolFailure
}
