// doctor.go — the thin delegation to internal/doctor (DESIGN A29): `cswap
// doctor`'s report over this switcher's store. Not pinned by any frozen
// interface (autoswitch.Switcher and tui.Facade are unchanged).
package core

import (
	"context"

	"git.dpemmons.com/dpemmons/cswap/internal/doctor"
)

// Doctor delegates to doctor.Run: the read-only token-ownership report.
func (sw *Switcher) Doctor(ctx context.Context, opts doctor.Options) (*doctor.Report, error) {
	return doctor.Run(ctx, sw.Store, opts)
}
