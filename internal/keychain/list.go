// list.go — the attribute-only Keychain listing cswap doctor's --keychain scan
// starts from (DESIGN A29, repair R2).
//
// Claude Code keeps a login per CLAUDE_CONFIG_DIR under a hashed service
// ("Claude Code-credentials-<8 hex>"), and the hash cannot be inverted, so the
// only way to find those logins is to list the Keychain. List runs
// `security dump-keychain <login keychain>` WITHOUT -d: security then prints
// each item's attributes and never its secret, so the listing decrypts nothing
// and (measured 2026-11-29, LEAD DECISIONS item 7) raises no prompt. A caller
// that wants an item's secret reads it with Get, one item at a time.
//
// The dump prints one block per item:
//
//	keychain: "/Users/u/Library/Keychains/login.keychain-db"
//	version: 512
//	class: "genp"
//	attributes:
//	    0x00000007 <blob>="Claude Code-credentials-260eced8"
//	    "acct"<blob>="u"
//	    "cdat"<timedate>=0x32303236313132373138353531385A00  "20261127185518Z\000"
//	    "mdat"<timedate>=0x32303236313132373138353531385A00  "20261127185518Z\000"
//	    "svce"<blob>="Claude Code-credentials-260eced8"
//
// Only class "genp" (generic password) blocks are returned, and of their
// attributes only svce, acct, cdat and mdat are read. A value is a quoted
// string (octal escapes for odd bytes), 0x-prefixed hex (security's form for a
// value with unprintable bytes, followed by a quoted rendering that is ignored),
// or <NULL>.
package keychain

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Item is one generic-password item's attributes as dump-keychain prints them:
// never its secret. Created and Modified are the cdat / mdat stamps as printed
// ("20261127185518Z"), "" when absent.
type Item struct {
	Service  string
	Account  string
	Created  string
	Modified string
}

// List dumps the login Keychain's attributes (never -d, so no secret is
// decrypted) and returns its generic-password items in dump order. A non-zero
// exit is a KeychainError, as is a timeout of the one spawn.
func (s Security) List() ([]Item, error) {
	path, err := s.loginKeychainPath()
	if err != nil {
		return nil, err
	}
	budget := listTimeout
	if s.Timeout > 0 {
		budget = s.Timeout
	}
	res, err := s.callWithin(budget, []string{s.bin(), "dump-keychain", path}, "")
	if err != nil {
		return nil, err
	}
	if res.rc != 0 {
		return nil, keychainErrorf("security dump-keychain failed (rc=%d): %s", res.rc, strings.TrimSpace(res.stderr))
	}
	return parseDump(res.stdout), nil
}

// loginKeychainPath is the keychain file List dumps: the LoginKeychain
// override, else ~/Library/Keychains/login.keychain-db.
func (s Security) loginKeychainPath() (string, error) {
	if s.LoginKeychain != "" {
		return s.LoginKeychain, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", keychainErrorf("cannot locate the login Keychain: %v", err)
	}
	return filepath.Join(home, "Library", "Keychains", "login.keychain-db"), nil
}

// parseDump reads dump-keychain output into the generic-password items it
// lists. Lines it does not recognise are skipped, so a format addition costs an
// attribute, never the listing.
func parseDump(out string) []Item {
	var items []Item
	var cur *Item
	class := ""
	flush := func() {
		if cur != nil && class == "genp" {
			items = append(items, *cur)
		}
		cur, class = nil, ""
	}
	for _, line := range strings.Split(out, "\n") {
		t := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(t, "keychain:"):
			flush()
			cur = &Item{}
		case cur == nil:
			continue
		case strings.HasPrefix(t, "class:"):
			class = parseValue(strings.TrimSpace(strings.TrimPrefix(t, "class:")))
		default:
			name, val, ok := parseAttr(t)
			if !ok {
				continue
			}
			switch name {
			case "svce":
				cur.Service = val
			case "acct":
				cur.Account = val
			case "cdat":
				cur.Created = val
			case "mdat":
				cur.Modified = val
			}
		}
	}
	flush()
	return items
}

// parseAttr splits one `"name"<type>=value` attribute line. A line whose name
// is not quoted (security prints some attributes by number) is not one.
func parseAttr(t string) (name, val string, ok bool) {
	if !strings.HasPrefix(t, `"`) {
		return "", "", false
	}
	end := strings.IndexByte(t[1:], '"')
	if end < 0 {
		return "", "", false
	}
	name = t[1 : 1+end]
	_, raw, found := strings.Cut(t[1+end+1:], "=")
	if !found {
		return "", "", false
	}
	return name, parseValue(raw), true
}

// parseValue decodes one printed value: <NULL> is "", 0x-hex is its bytes (a
// timedate's trailing NUL dropped), a quoted string is unescaped. A quoted
// value runs to the last quote on the line, not the first: security prints an
// embedded '"' raw, so `"a" b"` is the value `a" b`. Cutting at the first would
// turn a crafted service such as `Claude Code-credentials-1234abcd" x` into
// the name of a real login, which then passes the allowlist.
func parseValue(raw string) string {
	raw = strings.TrimSpace(raw)
	switch {
	case raw == "<NULL>":
		return ""
	case strings.HasPrefix(raw, "0x"):
		digits := raw[2:]
		if i := strings.IndexAny(digits, " \t"); i >= 0 {
			digits = digits[:i]
		}
		b, err := hex.DecodeString(digits)
		if err != nil {
			return ""
		}
		return strings.TrimRight(string(b), "\x00")
	case strings.HasPrefix(raw, `"`):
		body := raw[1:]
		if j := strings.LastIndexByte(body, '"'); j >= 0 {
			body = body[:j]
		}
		return strings.TrimRight(unescapeOctal(body), "\x00")
	default:
		return raw
	}
}

// unescapeOctal decodes a quoted value's body. security escapes only as \ooo
// (three octal digits: a backslash itself, and any byte outside printable
// ASCII) and writes every other byte, '"' included, as it is; a backslash
// followed by anything else is literal.
func unescapeOctal(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+3 < len(s) && isOctal(s[i+1]) && isOctal(s[i+2]) && isOctal(s[i+3]) {
			b.WriteByte((s[i+1]-'0')<<6 | (s[i+2]-'0')<<3 | (s[i+3] - '0'))
			i += 3
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

func isOctal(c byte) bool { return c >= '0' && c <= '7' }

// List returns the Fake's items sorted by service then account. The Fake
// records no timestamps, so Created and Modified are "".
func (f *Fake) List() ([]Item, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Item, 0, len(f.m))
	for k := range f.m {
		out = append(out, Item{Service: k[0], Account: k[1]})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Service != out[j].Service {
			return out[i].Service < out[j].Service
		}
		return out[i].Account < out[j].Account
	})
	return out, nil
}
