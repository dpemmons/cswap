// shared.go — the shared-token refresh guard's offline predicate (DESIGN A29):
// which holders keep a token that refreshing would rotate out from under
// someone else.
//
// A refresh consumes the refresh token it is given and hands back a successor,
// so the other holders of that lineage are left with a dead generation. When
// the other holder is the live login, Claude Code is logged out; when it is a
// slot under a different label, one of the two labels is wrong, and the refresh
// rotates a lineage the refreshing slot may not own. Neither needs a network
// call to see: both are fingerprint facts (oauth.CredentialFingerprint).
package ownership

// SharesToken reports, for each member (parallel to members), whether another
// holder of its credential's fingerprint is the live login or carries a
// different label. Such a member must not be fetched or refreshed: either
// action may rotate a token another holder relies on.
//
// The live login counts whatever its label says. A slot sharing it under the
// same label is a same-label duplicate of the live account, and refreshing that
// slot still consumes the generation Claude Code holds. Two slots under the same
// label and no live holder are the plain duplicate warning (Group.Duplicate),
// not this guard. A member with no credential joins no group and is never
// reported.
//
// The predicate is symmetric in the slots: it reports the live holder's own
// member too when a differently-labelled slot shares it. Excluding the active
// row is the caller's job (store.SharedTokenSlots), because only the caller
// knows which row the engine reads as the current account.
func SharesToken(members []Member) []bool {
	out := make([]bool, len(members))
	for _, g := range Groups(members) {
		for a, idx := range g.Indices {
			self := LabelOf(g.Members[a])
			for b, other := range g.Members {
				if a == b {
					continue
				}
				if other.Live || LabelOf(other) != self {
					out[idx] = true
					break
				}
			}
		}
	}
	return out
}
