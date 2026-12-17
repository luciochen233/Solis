package labelprint

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strconv"
)

// The sealed envelope of the label service's apps protocol, version 1. Both
// directions carry an AES-256-GCM box; the two directions use different keys
// derived from the pre-shared key, and the additional data names the app, the
// time and the operation, so a box cannot be replayed against another
// operation and an answer cannot be passed off as the answer to another
// question.

const (
	protocolVersion = 1
	nonceSize       = 12
	keySize         = 32

	requestInfo  = "niimbot-apps/1 request"
	responseInfo = "niimbot-apps/1 response"
)

// envelope is the JSON body of every request and response. A response has no
// App: the caller already knows whom it asked.
type envelope struct {
	V     int    `json:"v"`
	App   string `json:"app,omitempty"`
	TS    int64  `json:"ts"`
	Nonce string `json:"nonce"`
	Box   string `json:"box"`
}

// ParseKey decodes a pre-shared key as the label service shows it: 32 random
// bytes written as 43 characters of unpadded base64url.
func ParseKey(key string) ([]byte, error) {
	psk, err := base64.RawURLEncoding.DecodeString(key)
	if err != nil || len(psk) != keySize {
		return nil, errors.New("the key must be 43 characters of base64url (32 bytes)")
	}
	return psk, nil
}

// sealer holds the two directional ciphers derived from one pre-shared key.
type sealer struct {
	request  cipher.AEAD
	response cipher.AEAD
}

// deriveKey makes one directional key from the pre-shared key.
func deriveKey(psk []byte, info string) ([]byte, error) {
	return hkdf.Key(sha256.New, psk, nil, info, keySize)
}

func newSealer(psk []byte) (*sealer, error) {
	derive := func(info string) (cipher.AEAD, error) {
		key, err := deriveKey(psk, info)
		if err != nil {
			return nil, err
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, err
		}
		return cipher.NewGCM(block)
	}
	request, err := derive(requestInfo)
	if err != nil {
		return nil, err
	}
	response, err := derive(responseInfo)
	if err != nil {
		return nil, err
	}
	return &sealer{request: request, response: response}, nil
}

// requestAAD binds a request box to the app, the time and the operation.
func requestAAD(app string, ts int64, op string) []byte {
	return []byte(strconv.Itoa(protocolVersion) + "\n" + app + "\n" + strconv.FormatInt(ts, 10) + "\n" + op)
}

// responseAAD additionally binds a response box to the nonce of the request
// it answers, exactly as that nonce was sent.
func responseAAD(app string, ts int64, op, requestNonce string) []byte {
	return append(requestAAD(app, ts, op), []byte("\n"+requestNonce)...)
}

// seal encrypts plaintext and returns the box: ciphertext followed by the
// 16-byte tag, in standard base64.
func seal(aead cipher.AEAD, nonce, plaintext, aad []byte) string {
	return base64.StdEncoding.EncodeToString(aead.Seal(nil, nonce, plaintext, aad))
}

// open reverses seal. Every failure looks the same on purpose: a wrong key,
// a changed box and a box for another operation are not told apart.
func open(aead cipher.AEAD, nonce, box string, aad []byte) ([]byte, error) {
	n, err := base64.StdEncoding.DecodeString(nonce)
	if err != nil || len(n) != nonceSize {
		return nil, errors.New("bad nonce")
	}
	sealed, err := base64.StdEncoding.DecodeString(box)
	if err != nil {
		return nil, errors.New("bad box")
	}
	plaintext, err := aead.Open(nil, n, sealed, aad)
	if err != nil {
		return nil, errors.New("box does not open")
	}
	return plaintext, nil
}
