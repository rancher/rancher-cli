package httpx

import (
	"crypto/tls"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The names of the GODEBUG settings are built at run time so that a search of
// the source for a setting name finds only the file that reads them.
const (
	settingMLKEM     = "tls" + "mlkem"
	settingSecpMLKEM = "tls" + "secpmlkem"
	settingKex       = "tls" + "kex"
	settingAuth      = "tls" + "auth"
	settingDemote    = "tls" + "demote256ecc"
)

// TestEveryKeyExchangeGroupWithAGoNameIsInTheTable asserts, for each of the
// 65536 group ids, that every id for which crypto/tls prints a name has a row
// with that name (the IANA name for the P-256, P-384 and P-521 curves) and is
// post-quantum exactly when it is X25519MLKEM768, SecP256r1MLKEM768,
// SecP384r1MLKEM1024 or MLKEM1024; and that an id that it has no name for prints
// its CurveID form and is not post-quantum. A group that a later Go version has
// a name for fails the test until it has a row.
func TestEveryKeyExchangeGroupWithAGoNameIsInTheTable(t *testing.T) {
	t.Parallel()
	iana := map[tls.CurveID]string{tls.CurveP256: "secp256r1", tls.CurveP384: "secp384r1", tls.CurveP521: "secp521r1"}
	postQuantum := map[tls.CurveID]bool{tls.X25519MLKEM768: true, tls.SecP256r1MLKEM768: true, tls.SecP384r1MLKEM1024: true, tls.MLKEM1024: true}
	named := 0
	for n := range 65536 {
		id := tls.CurveID(n)
		if strings.HasPrefix(id.String(), "CurveID(") {
			assert.Equal(t, id.String(), KeyExchangeName(id), "id %d", n)
			assert.False(t, PostQuantum(id), "id %d", n)
			continue
		}
		named++
		row, ok := keyExchanges[id]
		if !assert.True(t, ok, "%s has no row", id) {
			continue
		}
		want := id.String()
		if name, ok := iana[id]; ok {
			want = name
		}
		assert.Equal(t, want, row.name, "id %d", n)
		assert.Equal(t, want, KeyExchangeName(id), "id %d", n)
		assert.Equal(t, postQuantum[id], PostQuantum(id), "%s", id)
	}
	assert.Equal(t, named, len(keyExchanges), "the table has a row for an id that crypto/tls has no name for")
	assert.Equal(t, 8, named, "the number of groups that crypto/tls has a name for changed; check the table")
}

// TestReadGodebug asserts which settings of the value of GODEBUG turn off a
// post-quantum group and which restrict the handshake: only a setting that turns
// off a group gives a warning; a setting that restricts what a handshake may use
// gives a note; a setting that only changes the order is listed nowhere; the
// last entry of a name wins; a pattern after the value is dropped; entries that
// are empty or have no equal sign are ignored.
func TestReadGodebug(t *testing.T) {
	t.Parallel()
	mlkem0, secp0 := settingMLKEM+"=0", settingSecpMLKEM+"=0"
	cases := []struct {
		name       string
		value      string
		settings   []string
		warning    []string
		notWarning []string
		note       []string
	}{
		{name: "empty", value: ""},
		{name: "unrelated settings", value: "http2client=0,panicnil=1"},
		{name: "mlkem off", value: mlkem0, settings: []string{mlkem0},
			warning: []string{mlkem0, "X25519MLKEM768, SecP256r1MLKEM768 and SecP384r1MLKEM1024", "remove " + mlkem0 + " from the GODEBUG environment variable"}},
		{name: "secpmlkem off", value: secp0, settings: []string{secp0},
			warning: []string{secp0, "SecP256r1MLKEM768 and SecP384r1MLKEM1024", "remove " + secp0}, notWarning: []string{"X25519MLKEM768"}},
		{name: "both off", value: secp0 + "," + mlkem0, settings: []string{mlkem0, secp0},
			warning: []string{mlkem0 + " and " + secp0, "which turn off", "X25519MLKEM768, SecP256r1MLKEM768 and SecP384r1MLKEM1024"}},
		{name: "mlkem on", value: settingMLKEM + "=1"},
		{name: "repeated name, the last wins and turns it off", value: settingMLKEM + "=1," + mlkem0, settings: []string{mlkem0}, warning: []string{mlkem0}},
		{name: "repeated name, the last wins and turns it on", value: mlkem0 + "," + settingMLKEM + "=1"},
		{name: "off among unrelated settings", value: "panicnil=1," + mlkem0 + ",http2client=0", settings: []string{mlkem0}, warning: []string{mlkem0}},
		{name: "key exchange pq restricts", value: settingKex + "=pq", settings: []string{settingKex + "=pq"},
			note: []string{settingKex + "=pq, which allows only the post-quantum key exchange groups"}},
		{name: "key exchange no256ecc restricts", value: settingKex + "=no256ecc", settings: []string{settingKex + "=no256ecc"},
			note: []string{"secp256r1 and X25519"}},
		{name: "key exchange all", value: settingKex + "=all"},
		{name: "authentication pq restricts", value: settingAuth + "=pq", settings: []string{settingAuth + "=pq"},
			note: []string{settingAuth + "=pq, which allows only ML-DSA keys"}},
		{name: "authentication no256ecc restricts", value: settingAuth + "=no256ecc", settings: []string{settingAuth + "=no256ecc"},
			note: []string{"RSA, ML-DSA, ECDSA P-384 and ECDSA P-521"}},
		{name: "both restrictions", value: settingAuth + "=pq," + settingKex + "=pq", settings: []string{settingKex + "=pq", settingAuth + "=pq"},
			note: []string{settingKex + "=pq, which", ", and " + settingAuth + "=pq, which"}},
		{name: "demote only changes the order", value: settingDemote + "=0"},
		{name: "pattern after the value", value: mlkem0 + "#x", settings: []string{mlkem0}, warning: []string{mlkem0}},
		{name: "pattern after a value that does not remove", value: settingMLKEM + "=1#x"},
		{name: "trailing comma and empty entries", value: ",," + mlkem0 + ",", settings: []string{mlkem0}, warning: []string{mlkem0}},
		{name: "entry with no equal sign", value: settingMLKEM + "," + settingKex},
		{name: "off and restricted", value: mlkem0 + "," + settingKex + "=pq", settings: []string{mlkem0, settingKex + "=pq"}, warning: []string{mlkem0}, note: []string{settingKex + "=pq"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ReadGodebug(tc.value)
			require.NotNil(t, got.Settings, "Settings is empty, never nil")
			assert.Equal(t, append([]string{}, tc.settings...), got.Settings)
			if tc.warning == nil {
				assert.Empty(t, got.Warning)
			}
			for _, want := range tc.warning {
				assert.Contains(t, got.Warning, want)
			}
			for _, not := range tc.notWarning {
				assert.NotContains(t, got.Warning, not)
			}
			if tc.note == nil {
				assert.Empty(t, got.Note)
			}
			for _, want := range tc.note {
				assert.Contains(t, got.Note, want)
			}
			assert.NotContains(t, got.Warning, "\n")
			assert.NotContains(t, got.Note, "\n")
		})
	}
}

// TestGodebugWarningRemedyHasNoShellSyntax asserts that the remedy of the
// warning is to remove the entry from the GODEBUG environment variable, with no
// shell command: the remedy is then valid on every operating system.
func TestGodebugWarningRemedyHasNoShellSyntax(t *testing.T) {
	t.Parallel()
	got := ReadGodebug(settingMLKEM + "=0")
	require.NotEmpty(t, got.Warning)
	for _, word := range []string{"unset", "export", "set ", "$", "%", "env "} {
		assert.NotContains(t, got.Warning, word)
	}
	assert.Contains(t, got.Warning, "remove "+settingMLKEM+"=0 from the GODEBUG environment variable")
}
