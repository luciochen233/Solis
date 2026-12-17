package labelprint

import (
	"encoding/base64"
	"encoding/hex"
	"testing"
)

// The test vectors at the end of the label service's APPS.md. A client that
// reproduces them seals and opens exactly as the service does.
func TestEnvelopeMatchesTheServiceVectors(t *testing.T) {
	const (
		key           = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"
		requestNonce  = "ZGVmZ2hpamtsbW5v"
		requestPlain  = `{"entries":[{"name":"Nikon Z8","qr":"https://luci.ooo/borp8o6f"}]}`
		requestBox    = "yecn3S8j1wOaQh7KM6GV0/OcrIL9oiotlAcwof0bq0nz54M1IczcnzbhjXvSBb+h6qbuKA/Ml2MpTmWCFpuZe/d6qLgWojPbsiqwsr+CRJLq1Q=="
		responseNonce = "yMnKy8zNzs/Q0dLT"
		responsePlain = `{"ok":true}`
		responseBox   = "NuudtP6+3GsdeSQQd1JQRrG1r9VMiFx6Qlde"
	)

	psk, err := ParseKey(key)
	if err != nil {
		t.Fatal(err)
	}
	for i, b := range psk {
		if int(b) != i {
			t.Fatalf("key byte %d is %d", i, b)
		}
	}
	// The derived keys themselves, so a wrong HKDF shows up as such.
	for info, want := range map[string]string{
		requestInfo:  "b0052af8ad044bf334ad9251884014cbd07a30f33f68d34b81d11fe9c3860455",
		responseInfo: "5c318cf5d15dec22393d730f027eb3cdd074ec718af39e66c7587d3edb327430",
	} {
		got, err := deriveKey(psk, info)
		if err != nil || hex.EncodeToString(got) != want {
			t.Errorf("key for %q = %x (%v), want %s", info, got, err, want)
		}
	}

	s, err := newSealer(psk)
	if err != nil {
		t.Fatal(err)
	}
	reqAAD := requestAAD("solis", 1797500000, "preview")
	if string(reqAAD) != "1\nsolis\n1797500000\npreview" {
		t.Errorf("request aad = %q", reqAAD)
	}
	nonce, _ := base64.StdEncoding.DecodeString(requestNonce)
	if got := seal(s.request, nonce, []byte(requestPlain), reqAAD); got != requestBox {
		t.Errorf("request box = %s", got)
	}

	resAAD := responseAAD("solis", 1797500001, "preview", requestNonce)
	if string(resAAD) != "1\nsolis\n1797500001\npreview\nZGVmZ2hpamtsbW5v" {
		t.Errorf("response aad = %q", resAAD)
	}
	plain, err := open(s.response, responseNonce, responseBox, resAAD)
	if err != nil || string(plain) != responsePlain {
		t.Errorf("response opens to %q (%v)", plain, err)
	}

	// The same box must not open for another operation, another request's
	// nonce, or with the request key.
	if _, err := open(s.response, responseNonce, responseBox, responseAAD("solis", 1797500001, "print", requestNonce)); err == nil {
		t.Error("response opened for another operation")
	}
	if _, err := open(s.response, responseNonce, responseBox, responseAAD("solis", 1797500001, "preview", "AAAAAAAAAAAAAAAA")); err == nil {
		t.Error("response opened for another request")
	}
	if _, err := open(s.request, responseNonce, responseBox, resAAD); err == nil {
		t.Error("response opened with the request key")
	}
}

func TestParseKey(t *testing.T) {
	for _, bad := range []string{
		"",
		"short",
		"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=", // padded
		"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh",   // 31 bytes
		"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdH+/",  // standard alphabet
	} {
		if _, err := ParseKey(bad); err == nil {
			t.Errorf("ParseKey(%q) accepted", bad)
		}
	}
}
