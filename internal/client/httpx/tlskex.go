package httpx

import (
	"crypto/tls"
	"fmt"
	"slices"
	"strings"
)

// keyExchange is what the CLI says about one key exchange group.
type keyExchange struct {
	name        string
	postQuantum bool
}

// keyExchanges has a row for every group that crypto/tls has a name for. The
// P-256, P-384 and P-521 curves use their IANA names (crypto/tls prints CurveP256
// for secp256r1); every other group uses the name that crypto/tls prints.
var keyExchanges = map[tls.CurveID]keyExchange{
	tls.CurveP256:          {"secp256r1", false},
	tls.CurveP384:          {"secp384r1", false},
	tls.CurveP521:          {"secp521r1", false},
	tls.X25519:             {"X25519", false},
	tls.MLKEM1024:          {"MLKEM1024", true},
	tls.SecP256r1MLKEM768:  {"SecP256r1MLKEM768", true},
	tls.X25519MLKEM768:     {"X25519MLKEM768", true},
	tls.SecP384r1MLKEM1024: {"SecP384r1MLKEM1024", true},
}

// KeyExchangeName is the name of a key exchange group: its IANA name for the
// P-256, P-384 and P-521 curves, the name that crypto/tls prints for the others,
// and the form CurveID(n) of crypto/tls for an id that it has no name for.
func KeyExchangeName(id tls.CurveID) string {
	if k, ok := keyExchanges[id]; ok {
		return k.name
	}
	return id.String()
}

// PostQuantum reports whether the key exchange group has a post-quantum
// part. An id that crypto/tls has no name for is not post-quantum.
func PostQuantum(id tls.CurveID) bool {
	return keyExchanges[id].postQuantum
}

// GodebugEffect is what a GODEBUG value changes in the TLS handshakes of the
// process.
type GodebugEffect struct {
	// Settings lists the settings that turn off a post-quantum key exchange
	// group (tlsmlkem=0, tlssecpmlkem=0) or restrict the key exchange groups
	// or the certificate keys (tlskex and tlsauth with no256ecc or pq), each as
	// name=value, in the order tlsmlkem, tlssecpmlkem, tlskex, tlsauth; empty,
	// never nil, when none is set.
	Settings []string
	// Warning is the text of the warning, with its remedy, when a setting turns
	// off a post-quantum key exchange group; empty when none does.
	Warning string
	// Note is the text of the note when a setting only restricts what a
	// handshake may use; empty when none does.
	Note string
}

// ReadGodebug reads the value of the GODEBUG environment variable the way Go
// does: a comma-separated list of name=value entries, the last entry of a
// name wins, an entry with no equal sign is ignored, and a value may end in a
// number sign and a pattern, which Go removes before it reads the value.
func ReadGodebug(value string) GodebugEffect {
	values := map[string]string{}
	for entry := range strings.SplitSeq(value, ",") {
		name, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if i := strings.IndexByte(v, '#'); i >= 0 {
			v = v[:i]
		}
		values[name] = v
	}

	effect := GodebugEffect{Settings: []string{}}
	var turnedOff []string
	var turnedOffBy []string
	if values["tlsmlkem"] == "0" {
		turnedOffBy = append(turnedOffBy, "tlsmlkem=0")
		turnedOff = append(turnedOff, KeyExchangeName(tls.X25519MLKEM768), KeyExchangeName(tls.SecP256r1MLKEM768), KeyExchangeName(tls.SecP384r1MLKEM1024))
	}
	if values["tlssecpmlkem"] == "0" {
		turnedOffBy = append(turnedOffBy, "tlssecpmlkem=0")
		for _, id := range []tls.CurveID{tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024} {
			if name := KeyExchangeName(id); !slices.Contains(turnedOff, name) {
				turnedOff = append(turnedOff, name)
			}
		}
	}
	effect.Settings = append(effect.Settings, turnedOffBy...)
	if len(turnedOffBy) > 0 {
		verb := "turns"
		if len(turnedOffBy) > 1 {
			verb = "turn"
		}
		effect.Warning = fmt.Sprintf("GODEBUG sets %s, which %s off the post-quantum key exchange groups %s for TLS connections of this command; remove %s from the GODEBUG environment variable to turn them on",
			joinWords(turnedOffBy), verb, joinWords(turnedOff), joinWords(turnedOffBy))
	}

	var restrictions []string
	if v := values["tlskex"]; v == "pq" || v == "no256ecc" {
		effect.Settings = append(effect.Settings, "tlskex="+v)
		restriction := "allows only the post-quantum key exchange groups"
		if v == "no256ecc" {
			restriction = "turns off the key exchange groups " + KeyExchangeName(tls.CurveP256) + " and " + KeyExchangeName(tls.X25519)
		}
		restrictions = append(restrictions, "tlskex="+v+", which "+restriction)
	}
	if v := values["tlsauth"]; v == "pq" || v == "no256ecc" {
		effect.Settings = append(effect.Settings, "tlsauth="+v)
		restriction := "allows only ML-DSA keys in the server's certificates"
		if v == "no256ecc" {
			restriction = "allows only RSA, ML-DSA, ECDSA P-384 and ECDSA P-521 keys in the server's certificates"
		}
		restrictions = append(restrictions, "tlsauth="+v+", which "+restriction)
	}
	if len(restrictions) > 0 {
		effect.Note = "GODEBUG sets " + strings.Join(restrictions, ", and ")
	}
	return effect
}

// joinWords joins words with commas and a final "and".
func joinWords(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}
