package webpush

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
)

// recordSize is the aes128gcm record size: one record holds the whole message
// (RFC 8291 §4), and push services take bodies of up to 4096 octets.
const recordSize = 4096

// maxPlaintext is what is left after the 86-octet header, the padding
// delimiter and the GCM tag.
const maxPlaintext = recordSize - 86 - 1 - 16

// encrypt seals plaintext for a subscription (RFC 8291, aes128gcm): only the
// browser holding the subscription's private key reads it.
func encrypt(plaintext, uaPublic, authSecret []byte) ([]byte, error) {
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return seal(plaintext, uaPublic, authSecret, key, salt)
}

// seal is encrypt with the per-message key and salt given.
func seal(plaintext, uaPublic, authSecret []byte, key *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(plaintext) > maxPlaintext {
		return nil, fmt.Errorf("webpush: message of %d octets, at most %d fit", len(plaintext), maxPlaintext)
	}
	if len(authSecret) != 16 {
		return nil, errors.New("webpush: auth secret is not 16 octets")
	}
	ua, err := ecdh.P256().NewPublicKey(uaPublic)
	if err != nil {
		return nil, fmt.Errorf("webpush: p256dh: %w", err)
	}
	shared, err := key.ECDH(ua)
	if err != nil {
		return nil, fmt.Errorf("webpush: ecdh: %w", err)
	}
	asPublic := key.PublicKey().Bytes()
	ikm, err := hkdf.Key(sha256.New, shared, authSecret, "WebPush: info\x00"+string(uaPublic)+string(asPublic), 32)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	out := append([]byte(nil), salt...)
	out = binary.BigEndian.AppendUint32(out, recordSize)
	out = append(out, byte(len(asPublic)))
	out = append(out, asPublic...)
	// 0x02 ends the last record's content.
	return gcm.Seal(out, nonce, append(append([]byte(nil), plaintext...), 2), nil), nil
}
