package keychain

import (
	"reflect"
	"strings"
	"testing"
)

// dumpFixture is attribute-only `security dump-keychain` output in the shape
// measured on 2026-11-29 (LEAD DECISIONS item 7), plus the edge shapes the
// parser must survive: an internet-password block, an item whose account is
// printed as hex (as security prints any value with a byte outside printable
// ASCII), a numbered attribute line, and a <NULL> service.
const dumpFixture = `keychain: "/Users/u/Library/Keychains/login.keychain-db"
version: 512
class: "genp"
attributes:
    0x00000007 <blob>="Claude Code-credentials-260eced8"
    0x00000008 <blob>=<NULL>
    "acct"<blob>="dpemmons"
    "cdat"<timedate>=0x32303236313132373138353531385A00  "20261127185518Z\000"
    "crtr"<uint32>=<NULL>
    "desc"<blob>=<NULL>
    "mdat"<timedate>=0x32303236313132383039303030305A00  "20261128090000Z\000"
    "svce"<blob>="Claude Code-credentials-260eced8"
    "type"<uint32>=<NULL>
keychain: "/Users/u/Library/Keychains/login.keychain-db"
version: 512
class: "inet"
attributes:
    "acct"<blob>="dpemmons"
    "srvr"<blob>="example.com"
    "svce"<blob>="not-a-generic-password"
keychain: "/Users/u/Library/Keychains/login.keychain-db"
version: 512
class: "genp"
attributes:
    "acct"<blob>=0x6470656D6D6F6E73  "dpemmons"
    "svce"<blob>="Claude Code-credentials"
keychain: "/Users/u/Library/Keychains/login.keychain-db"
version: 512
class: "genp"
attributes:
    "acct"<blob>=0x636166C3A9  "caf\303\251"
    "svce"<blob>=<NULL>
`

// TestParseDumpReadsGenericPasswordAttributes pins the dump parser: only genp
// blocks are items; svce, acct, cdat and mdat are read from quoted, hex and
// octal-escaped values, with a timedate's trailing NUL dropped; numbered and
// other attributes are ignored.
func TestParseDumpReadsGenericPasswordAttributes(t *testing.T) {
	got := parseDump(dumpFixture)
	want := []Item{
		{Service: "Claude Code-credentials-260eced8", Account: "dpemmons", Created: "20261127185518Z", Modified: "20261128090000Z"},
		{Service: "Claude Code-credentials", Account: "dpemmons"},
		{Service: "", Account: "café"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseDump =\n%+v\nwant\n%+v", got, want)
	}
}

// TestParseDumpQuotedValuesRunToTheLastQuote pins the quoted form as security
// prints it: '"' raw, a backslash as \134, nothing else escaped. A service
// with an embedded quote is read whole, so the crafted name below stays
// distinct from the real login it starts with (and fails the allowlist), and
// the real login is listed once.
func TestParseDumpQuotedValuesRunToTheLastQuote(t *testing.T) {
	const dump = `keychain: "/Users/u/Library/Keychains/login.keychain-db"
class: "genp"
attributes:
    "acct"<blob>="dpemmons"
    "svce"<blob>="Claude Code-credentials-1234abcd" x"
keychain: "/Users/u/Library/Keychains/login.keychain-db"
class: "genp"
attributes:
    "acct"<blob>="a\134b\c"
    "svce"<blob>="Claude Code-credentials-1234abcd"
`
	got := parseDump(dump)
	want := []Item{
		{Service: `Claude Code-credentials-1234abcd" x`, Account: "dpemmons"},
		{Service: "Claude Code-credentials-1234abcd", Account: `a\b\c`},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseDump =\n%+v\nwant\n%+v", got, want)
	}
}

// TestListDumpsAttributesOnly pins List's invocation: one dump-keychain spawn
// on the login Keychain file, never with -d (which would decrypt every secret),
// and a non-zero exit is an unusable-Keychain error.
func TestListDumpsAttributesOnly(t *testing.T) {
	rec := &recordExec{res: execResult{rc: 0, stdout: dumpFixture}}
	s := Security{Exec: rec.fn, LoginKeychain: "/k/login.keychain-db"}
	items, err := s.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if want := []string{securityBin, "dump-keychain", "/k/login.keychain-db"}; !reflect.DeepEqual(rec.argv, want) {
		t.Errorf("argv = %q, want %q", rec.argv, want)
	}
	for _, a := range rec.argv {
		if strings.HasPrefix(a, "-") {
			t.Errorf("argv carries flag %q; the listing must be attribute-only", a)
		}
	}
	if len(items) != 3 {
		t.Errorf("items = %d, want 3", len(items))
	}

	failing := Security{Exec: (&recordExec{res: execResult{rc: 51, stderr: "denied"}}).fn, LoginKeychain: "/k"}
	if _, err := failing.List(); !IsUnusable(err) {
		t.Errorf("rc 51 err = %v, want an unusable-Keychain error", err)
	}
}

// TestFakeListReportsEveryItemSorted pins the Fake's listing: every stored
// (service, account), sorted, with no secret in the result.
func TestFakeListReportsEveryItemSorted(t *testing.T) {
	f := NewFake()
	_ = f.Set("b", "u", "SECRET-1")
	_ = f.Set("a", "v", "SECRET-2")
	_ = f.Set("a", "u", "SECRET-3")
	items, err := f.List()
	if err != nil {
		t.Fatal(err)
	}
	want := []Item{{Service: "a", Account: "u"}, {Service: "a", Account: "v"}, {Service: "b", Account: "u"}}
	if !reflect.DeepEqual(items, want) {
		t.Errorf("List = %+v, want %+v", items, want)
	}
}
