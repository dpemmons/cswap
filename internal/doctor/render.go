// render.go — the human doctor report (DESIGN A29, Output). The JSON document
// is the Report itself; this is the same content for a terminal: a header that
// says which live login was inspected, the live login, every slot, the Keychain
// logins a --keychain scan read, the repairs made and those skipped, the findings that remain
// with their remedies, the notices, and a closing verdict line.
// Fingerprints are shortened here and never accompanied by a token.
package doctor

import (
	"fmt"
	"io"
	"strings"

	"git.dpemmons.com/dpemmons/cswap/internal/printer"
)

// shortHexLen is how many hex digits of a fingerprint the text report prints.
const shortHexLen = 12

// Short abbreviates a fingerprint for display: its "sha256:" / "sha256-full:"
// prefix and the first shortHexLen hex digits. "" stays "".
func Short(fp string) string {
	prefix, hex, ok := strings.Cut(fp, ":")
	if !ok || len(hex) <= shortHexLen {
		return fp
	}
	return prefix + ":" + hex[:shortHexLen]
}

// WriteText writes the human report to w.
func WriteText(w io.Writer, r *Report) {
	switch {
	case !r.Fix && anyRefreshAttempted(r.Repairs):
		fmt.Fprintln(w, printer.Bolded("cswap doctor --refresh")+printer.Dimmed(" — report only; nothing was changed but the refreshes below."))
	case !r.Fix:
		fmt.Fprintln(w, printer.Bolded("cswap doctor")+printer.Dimmed(" — report only; nothing was changed."))
	case anyApplied(r.Repairs):
		fmt.Fprintln(w, printer.Bolded("cswap doctor --fix")+printer.Dimmed(" — the accounts below are as the repairs left them."))
	default:
		fmt.Fprintln(w, printer.Bolded("cswap doctor --fix")+printer.Dimmed(" — nothing was changed."))
	}
	if r.Live.ConfigDir != "" {
		fmt.Fprintf(w, "Inspecting the login in CLAUDE_CONFIG_DIR=%s, not Claude Code's default login.\n", r.Live.ConfigDir)
	} else {
		fmt.Fprintln(w, "Inspecting Claude Code's default login.")
	}

	fmt.Fprintln(w)
	fmt.Fprintln(w, printer.Bolded("Live login"))
	label := r.Live.LabelEmail
	switch {
	case label == "":
		label = "(no label)"
	case r.Live.Slot != nil:
		label += fmt.Sprintf(" (Account-%d)", *r.Live.Slot)
	default:
		label += " (not managed)"
	}
	fmt.Fprintf(w, "  label    %s\n", label)
	fmt.Fprintf(w, "  token    %s\n", fpText(r.Live.Fingerprint))
	fmt.Fprintf(w, "  verdict  %s\n", verdictText(r.Live.Verdict, r.Live.Reason, r.Live.Owner))

	fmt.Fprintln(w)
	fmt.Fprintln(w, printer.Bolded("Accounts"))
	if len(r.Slots) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	emailW := 0
	for _, s := range r.Slots {
		emailW = max(emailW, len(s.Email))
	}
	for _, s := range r.Slots {
		line := fmt.Sprintf("  %3d  %-*s  %-*s  %s", s.Number, emailW, s.Email,
			len("sha256-full:")+shortHexLen, fpText(s.Fingerprint), verdictText(s.Verdict, s.Reason, s.Owner))
		if len(s.SharedWith) > 0 {
			line += "; shared with " + strings.Join(s.SharedWith, ", ")
		}
		if s.SetAside != nil {
			line += " " + printer.Dimmed(s.SetAside.Marker())
		}
		fmt.Fprintln(w, line)
	}

	if r.KeychainScanned {
		fmt.Fprintln(w)
		fmt.Fprintln(w, printer.Bolded("Keychain logins"))
		if len(r.Orphans) == 0 {
			fmt.Fprintln(w, "  (none found)")
		}
		for _, o := range r.Orphans {
			line := fmt.Sprintf("  %s  %s  %s", o.Service, Short(o.Fingerprint), orphanText(o))
			if o.Modified != "" {
				line += printer.Dimmed(" (modified " + o.Modified + ")")
			}
			fmt.Fprintln(w, line)
		}
	}

	made, skipped := splitRepairs(r.Repairs)
	if len(made) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, printer.Bolded(fmt.Sprintf("Repairs (%d)", len(made))))
		for _, rp := range made {
			mark := printer.Accent("+")
			if rp.Result != RepairApplied {
				mark = printer.Yellowed("!")
			}
			fmt.Fprintf(w, "  %s %s %s\n", mark, rp.Kind, printer.Dimmed(rp.Result))
			fmt.Fprintf(w, "    %s\n", rp.Detail)
		}
	}
	if len(skipped) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, printer.Bolded(fmt.Sprintf("Skipped (%d)", len(skipped))))
		for _, rp := range skipped {
			fmt.Fprintf(w, "  %s %s\n", printer.Dimmed("-"), rp.Kind)
			fmt.Fprintf(w, "    %s\n", rp.Detail)
		}
	}

	if len(r.Findings) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, printer.Bolded(fmt.Sprintf("Findings (%d)", len(r.Findings))))
		for _, f := range r.Findings {
			fmt.Fprintf(w, "  %s %s\n", printer.Yellowed("!"), printer.Yellowed(f.Kind)+printer.Dimmed(" "+Short(f.Fingerprint)))
			fmt.Fprintf(w, "    %s\n", f.Remedy)
		}
	}

	if len(r.Notices) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, printer.Bolded("Notices"))
		for _, n := range r.Notices {
			fmt.Fprintf(w, "  - %s\n", n)
		}
	}

	fmt.Fprintln(w)
	switch n := len(r.Findings); n {
	case 0:
		fmt.Fprintln(w, printer.Accent("No actionable findings."))
	case 1:
		fmt.Fprintln(w, printer.Yellowed("1 actionable finding."))
	default:
		fmt.Fprintln(w, printer.Yellowed(fmt.Sprintf("%d actionable findings.", n)))
	}
}

// splitRepairs separates the repairs that were attempted (applied or failed)
// from the ones refused before anything was changed, in their original order.
// The text report counts only the first as repairs.
func splitRepairs(repairs []Repair) (made, skipped []Repair) {
	for _, rp := range repairs {
		if rp.Result == RepairRefused {
			skipped = append(skipped, rp)
		} else {
			made = append(made, rp)
		}
	}
	return made, skipped
}

// anyRefreshAttempted reports whether a --refresh grant was made: applied, or
// failed after the attempt (a dead token is recorded dead; an unsaved rotation
// consumed the stored generation). A refused refresh made none.
func anyRefreshAttempted(repairs []Repair) bool {
	for _, r := range repairs {
		if r.Kind == RepairRefreshed && r.Result != RepairRefused {
			return true
		}
	}
	return false
}

// heldText is an OrphanHeld login's verdict. Every holder joins the fingerprint
// grouping, Keychain logins included, so the other holder may be a second
// per-directory login rather than an account or the live login.
const heldText = "held by an account, the live login or another Keychain login"

// orphanText renders a Keychain login's verdict: "adoptable into Account-3
// (c@x.com's)", heldText, "unverified (expired)".
func orphanText(o Orphan) string {
	switch o.Verdict {
	case OrphanAdoptable:
		return printer.Accent(fmt.Sprintf("%s's; adoptable into Account-%s", ownerName(o.Owner), joinInts(o.CandidateSlots)))
	case OrphanAmbiguous:
		return printer.Yellowed(fmt.Sprintf("%s's; ambiguous (could be Account-%s)", ownerName(o.Owner), joinInts(o.CandidateSlots)))
	case OrphanNoTarget:
		return ownerName(o.Owner) + "'s; no account needs it"
	case OrphanHeld:
		return printer.Dimmed(heldText)
	default:
		return verdictText(o.Verdict, o.Reason, o.Owner)
	}
}

// joinInts renders slot numbers as "3", "3, Account-5".
func joinInts(nums []int) string {
	parts := make([]string, len(nums))
	for i, n := range nums {
		parts[i] = fmt.Sprint(n)
	}
	return strings.Join(parts, ", Account-")
}

// fpText renders a fingerprint column: shortened, or "-" when there is none.
func fpText(fp *string) string {
	if fp == nil {
		return "-"
	}
	return Short(*fp)
}

// verdictText renders a verdict with its owner and reason: "match",
// "mismatch: holds b@x.com's token (email differs)", "unverified (expired)".
func verdictText(verdict, reason string, owner *Owner) string {
	paren := ""
	if reason != "" {
		paren = " (" + reason + ")"
	}
	switch verdict {
	case VerdictMismatch:
		return printer.Yellowed("mismatch: holds "+ownerName(owner)+"'s token") + paren
	case VerdictInconclusive:
		return "inconclusive: token is " + ownerName(owner) + "'s" + paren
	case VerdictUnverified:
		return printer.Dimmed("unverified" + paren)
	default:
		return verdict + paren
	}
}

// ownerName is an owner's email, or "another account" when the profile gave
// none.
func ownerName(o *Owner) string {
	if o == nil || o.Email == "" {
		return "another account"
	}
	return o.Email
}
