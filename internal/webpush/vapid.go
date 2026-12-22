package webpush

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"time"

	"github.com/naozhi/naozhi/internal/osutil/jsonfile"
)

var b64 = base64.RawURLEncoding

const (
	// jwtLife is how long a VAPID token is good for (at most 24 hours, RFC
	// 8292 §2); it is signed again once jwtReuse has passed. Apple asks for no
	// more than one new token an hour.
	jwtLife  = 12 * time.Hour
	jwtReuse = 6 * time.Hour
	// contact is the token's "sub", which Apple requires to be a real URL. The
	// project's page, the same for every deployment: nothing about this one.
	contact = "https://github.com/KevinZhao/naozhi"
)

// vapidFile is vapid.json.
type vapidFile struct {
	Private string `json:"private"` // base64url PKCS#8
}

// vapid is the gateway's identity towards the push services (RFC 8292). A
// subscription is bound to its public key: losing it ends them all.
type vapid struct {
	key    *ecdsa.PrivateKey
	public []byte // uncompressed point

	mu     sync.Mutex
	tokens map[string]token // by push service origin
}

type token struct {
	jwt    string
	signed time.Time
}

func newVAPID(key *ecdsa.PrivateKey) (*vapid, error) {
	pub, err := key.PublicKey.ECDH()
	if err != nil {
		return nil, fmt.Errorf("webpush: vapid key: %w", err)
	}
	return &vapid{key: key, public: pub.Bytes(), tokens: map[string]token{}}, nil
}

// openVAPID reads the key of path, or makes one when there is no file. A file
// that cannot be used is an error, never replaced.
func openVAPID(path string) (*vapid, error) {
	f, out, err := jsonfile.Load[vapidFile](path, jsonfile.Options{
		MaxBytes: 4 << 10, Label: "webpush vapid", Corrupt: jsonfile.LeaveCorrupt,
	})
	if err != nil {
		return nil, err
	}
	switch out {
	case jsonfile.Parsed:
		der, err := b64.DecodeString(f.Private)
		if err != nil {
			return nil, fmt.Errorf("webpush: %s: %w", path, err)
		}
		k, err := x509.ParsePKCS8PrivateKey(der)
		if err != nil {
			return nil, fmt.Errorf("webpush: %s: %w", path, err)
		}
		key, ok := k.(*ecdsa.PrivateKey)
		if !ok || key.Curve != elliptic.P256() {
			return nil, fmt.Errorf("webpush: %s holds no P-256 key", path)
		}
		return newVAPID(key)
	case jsonfile.Absent:
	default:
		return nil, fmt.Errorf("webpush: %s is not readable JSON", path)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	if path != "" {
		if err := writeJSON(path, vapidFile{Private: b64.EncodeToString(der)}); err != nil {
			return nil, err
		}
	}
	return newVAPID(key)
}

// authorization is the Authorization header for endpoint.
func (v *vapid) authorization(endpoint string, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return "", errors.New("webpush: endpoint is no URL")
	}
	aud := audience(u)
	v.mu.Lock()
	defer v.mu.Unlock()
	t, ok := v.tokens[aud]
	// A clock set back makes a kept token look signed in the future.
	if age := now.Sub(t.signed); !ok || age >= jwtReuse || age < 0 {
		jwt, err := v.sign(aud, now)
		if err != nil {
			return "", err
		}
		t = token{jwt: jwt, signed: now}
		v.tokens[aud] = t
	}
	return "vapid t=" + t.jwt + ", k=" + b64.EncodeToString(v.public), nil
}

// audience is the origin a token is for, and kept under.
func audience(u *url.URL) string { return u.Scheme + "://" + u.Host }

// forget drops the token kept for endpoint's service, which refused it.
func (v *vapid) forget(endpoint string) {
	if u, err := url.Parse(endpoint); err == nil {
		v.mu.Lock()
		delete(v.tokens, audience(u))
		v.mu.Unlock()
	}
}

func (v *vapid) sign(aud string, now time.Time) (string, error) {
	claims, err := json.Marshal(map[string]any{"aud": aud, "exp": now.Add(jwtLife).Unix(), "sub": contact})
	if err != nil {
		return "", err
	}
	body := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + b64.EncodeToString(claims)
	sum := sha256.Sum256([]byte(body))
	r, s, err := ecdsa.Sign(rand.Reader, v.key, sum[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return body + "." + b64.EncodeToString(sig), nil
}
