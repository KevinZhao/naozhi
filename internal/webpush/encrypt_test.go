package webpush

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func unb64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := b64.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The example of RFC 8291 §5 and Appendix A.
func TestSeal_RFC8291(t *testing.T) {
	key, err := ecdh.P256().NewPrivateKey(unb64(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := seal([]byte("When I grow up, I want to be a watermelon"),
		unb64(t, "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"),
		unb64(t, "BTBZMqHH6r4Tts7J_aSIgg"), key, unb64(t, "DGv6ra1nlYgDCS1FRnbzlw"))
	if err != nil {
		t.Fatal(err)
	}
	const want = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if enc := b64.EncodeToString(got); enc != want {
		t.Errorf("sealed\n%s, want\n%s", enc, want)
	}
}

func TestEncrypt_Limits(t *testing.T) {
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	pub, auth := ua.PublicKey().Bytes(), make([]byte, 16)
	body, err := encrypt(make([]byte, maxPlaintext), pub, auth)
	if err != nil || len(body) != recordSize {
		t.Errorf("largest message: %d octets, %v; want %d", len(body), err, recordSize)
	}
	again, _ := encrypt(make([]byte, maxPlaintext), pub, auth)
	if string(body) == string(again) {
		t.Error("two messages share key and salt")
	}
	for name, f := range map[string]func() ([]byte, error){
		"too long":  func() ([]byte, error) { return encrypt(make([]byte, maxPlaintext+1), pub, auth) },
		"bad point": func() ([]byte, error) { return encrypt(nil, make([]byte, 65), auth) },
		"bad auth":  func() ([]byte, error) { return encrypt(nil, pub, auth[:15]) },
	} {
		if _, err := f(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestVAPID_Authorization(t *testing.T) {
	v, err := openVAPID("")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	h, err := v.authorization("https://web.push.apple.com/QOx/secret-path", now)
	if err != nil {
		t.Fatal(err)
	}
	rest, k, found := strings.Cut(strings.TrimPrefix(h, "vapid t="), ", k=")
	parts := strings.Split(rest, ".")
	if !found || len(parts) != 3 {
		t.Fatalf("header %q", h)
	}
	x, y := elliptic.Unmarshal(elliptic.P256(), unb64(t, k)) //nolint:staticcheck // a verifier of its own
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	sig := unb64(t, parts[2])
	pub := &ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}
	if len(sig) != 64 || !ecdsa.Verify(pub, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Error("the signature does not verify")
	}
	var c struct {
		Aud, Sub string
		Exp      int64
	}
	if err := json.Unmarshal(unb64(t, parts[1]), &c); err != nil {
		t.Fatal(err)
	}
	if c.Aud != "https://web.push.apple.com" || !strings.HasPrefix(c.Sub, "https://") {
		t.Errorf("claims %+v", c)
	}
	if left := time.Unix(c.Exp, 0).Sub(now); left <= 0 || left > 24*time.Hour {
		t.Errorf("expires in %v", left)
	}
	if again, _ := v.authorization("https://web.push.apple.com/other", now.Add(5*time.Hour)); again != h {
		t.Error("a token within its reuse time was signed again")
	}
	if later, _ := v.authorization("https://web.push.apple.com/other", now.Add(7*time.Hour)); later == h {
		t.Error("the token is never signed again")
	}
	if other, _ := v.authorization("https://fcm.googleapis.com/x", now); other == h {
		t.Error("two push services got one token")
	}
}

func TestVAPID_KeyIsKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "webpush", "vapid.json")
	a, err := openVAPID(path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := openVAPID(path)
	if err != nil || string(a.public) != string(b.public) {
		t.Errorf("reopened: %v, same key %v", err, string(a.public) == string(b.public))
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
	for _, spoiled := range []string{"{", `{"private":"AAAA"}`} {
		if err := os.WriteFile(path, []byte(spoiled), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openVAPID(path); err == nil {
			t.Errorf("%q: opened", spoiled)
		}
		if got, _ := os.ReadFile(path); string(got) != spoiled {
			t.Errorf("%q was replaced: every subscription would be lost", spoiled)
		}
	}
}
