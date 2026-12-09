// loginhint.go — the renewal hint a needs-login sentinel note carries (DESIGN
// A32): which command signs the account in again, worked out from the row it is
// shown on.
//
// The four sentinels cswap login's needs-login list reports (relogin_required,
// no_credentials, set_aside, shared_token; needslogin.go) are fixed by signing
// the account in again. For an inactive OAuth slot that is `cswap login N`,
// with N the slot number the command takes as its SLOT argument. The active
// account is listed by cswap login but refused (NeedsLoginRow.Loginable), so its
// note points at Claude Code's /login and `cswap add` instead, the same words
// the status view's login-expiry line uses. An API-key slot is never signed in
// by cswap login, so its note names no command.
//
// The parts live here so `cswap list`/`cswap status` (render.go) and the TUI
// (tui/data.go) build their notes from one table and one rule; each surface
// joins them its own way: here the cause comes first and the hint follows it,
// as the account-agnostic note always read; the TUI puts the hint first so a
// narrow row sheds the cause (tui sentinelLadder).
package reporting

import (
	"git.dpemmons.com/dpemmons/cswap/internal/jsonout"
	"git.dpemmons.com/dpemmons/cswap/internal/platform"
)

// renewalPlatform is the host platform the renewal rule checks for Windows,
// where login.Run refuses every cswap login (a test seam).
var renewalPlatform = platform.Detect

// Renewal is how an account in a needs-login sentinel state is signed in again.
type Renewal int

const (
	// RenewalNone: the sentinel is not a login fault, or nothing cswap offers
	// renews it (an API-key slot); the note names no command.
	RenewalNone Renewal = iota
	// RenewalCswapLogin: an inactive OAuth slot; `cswap login N` renews it.
	RenewalCswapLogin
	// RenewalClaudeCode: the active account, whose credential is the live login
	// cswap login never touches; renew it in Claude Code, then `cswap add`.
	RenewalClaudeCode
)

// ClaudeCodeRenewal is the active account's renewal route, worded as the status
// view's login-expiry line words it (statusLoginLine).
const ClaudeCodeRenewal = "renew with /login in Claude Code, then cswap add"

// sentinelPart is a hinted sentinel note split at its dash: the state, and the
// cause that follows it ("" when the state needs no explaining).
type sentinelPart struct{ head, cause string }

// hintedSentinels holds the sentinels whose note carries a renewal hint, split
// into head and cause. Joined with no hint (hintedNote(head, cause, "")), the
// set-aside and shared-token parts are exactly their sentinelNotes wording.
var hintedSentinels = map[string]sentinelPart{
	jsonout.UsageReloginRequired: {"re-login needed", "login expired or refresh token dead"},
	jsonout.UsageNoCredentials:   {"no credentials", ""},
	jsonout.UsageSetAside:        {"set aside", "holds another account's token; not fetched or switched to"},
	jsonout.UsageSharedToken:     {"shared token", "another login holds this token; not fetched or refreshed"},
}

// SentinelParts returns a hinted sentinel's head and cause; ok is false for
// every other sentinel.
func SentinelParts(sentinel string) (head, cause string, ok bool) {
	p, ok := hintedSentinels[sentinel]
	return p.head, p.cause, ok
}

// SentinelRenewal is how the account on a row showing sentinel is renewed.
// active is the row's IsActive, kind its record kind ("api_key" or anything
// else). The rule is cswap login's own: it lists every hinted sentinel, signs in
// any slot that is not active (NeedsLoginRow.Loginable), and refuses an
// API-key account. On Windows cswap login refuses every account, so an
// inactive slot gets the Claude Code route its refusal names instead (or no
// hint, for the set-aside and shared-token states). Only re-login-needed and
// no-credentials can sit on the active row; the set-aside and shared-token sentinels are inactive-only, so an
// active row carrying one gets no hint.
func SentinelRenewal(sentinel string, active bool, kind string) Renewal {
	if _, ok := hintedSentinels[sentinel]; !ok || kind == "api_key" {
		return RenewalNone
	}
	if !active && renewalPlatform() != platform.Windows {
		return RenewalCswapLogin
	}
	switch sentinel {
	case jsonout.UsageReloginRequired, jsonout.UsageNoCredentials:
		return RenewalClaudeCode
	}
	return RenewalNone
}

// hintedNote joins a head, a cause and a hint: "head — cause; hint", dropping
// whichever of cause and hint is empty ("head — hint", "head — cause", "head").
func hintedNote(head, cause, hint string) string {
	tail := cause
	switch {
	case cause == "":
		tail = hint
	case hint != "":
		tail = cause + "; " + hint
	}
	if tail == "" {
		return head
	}
	return head + " — " + tail
}

// noteSlot is the row a usage note is rendered for: the slot number cswap login
// takes, whether it is the active account, and its record kind. The zero value
// is "no row known", which renders every note account-agnostic.
type noteSlot struct {
	num    string
	active bool
	kind   string
}

// sentinelNoteFor is the `cswap list`/`cswap status` note for sentinel on row
// slot (DESIGN A32): an inactive slot's needs-login note ends "run: cswap login
// N"; the active account's ends with ClaudeCodeRenewal. No "in another
// terminal": these commands return the terminal they ran in. Every other
// sentinel, and every sentinel on an unknown row, reads its sentinelNotes
// wording, falling back to the raw sentinel string.
func sentinelNoteFor(sentinel string, slot noteSlot) string {
	note := sentinelNotes[sentinel]
	if note == "" {
		note = sentinel
	}
	if slot.num == "" {
		return note
	}
	p := hintedSentinels[sentinel]
	switch SentinelRenewal(sentinel, slot.active, slot.kind) {
	case RenewalCswapLogin:
		return hintedNote(p.head, p.cause, "run: cswap login "+slot.num)
	case RenewalClaudeCode:
		return hintedNote(p.head, p.cause, ClaudeCodeRenewal)
	}
	return note
}
