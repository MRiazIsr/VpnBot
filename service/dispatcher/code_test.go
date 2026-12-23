package dispatcher

import (
	"bytes"
	"crypto/rand"
	"strings"
	"testing"
)

func TestNewCode_AlphabetAndLength(t *testing.T) {
	for i := 0; i < 200; i++ {
		c, err := NewCode(rand.Reader)
		if err != nil || len(c) != 8 || strings.Trim(c, "ABCDEFGHJKMNPQRSTUVWXYZ23456789") != "" {
			t.Fatalf("NewCode = %q, %v", c, err)
		}
	}
}

// Байты от 248 отбрасываются: иначе первые знаки алфавита выпадали бы чаще.
func TestNewCode_SkipsBiasedBytes(t *testing.T) {
	c, err := NewCode(bytes.NewReader([]byte{255, 248, 0, 1, 250, 2, 3, 4, 5, 6, 247}))
	if err != nil || c != "ABCDEFG9" {
		t.Fatalf("NewCode = %q, %v; ждали ABCDEFG9", c, err)
	}
	if c, err := NewCode(bytes.NewReader([]byte{0, 1, 2})); err == nil {
		t.Fatalf("случайных байтов не хватило, а код выдан: %q", c)
	}
}

func TestNormalizeCode(t *testing.T) {
	for in, want := range map[string]string{
		"K7QM2XRD": "K7QM2XRD", "k7qm-2xrd": "K7QM2XRD", " K7QM 2XRD ": "K7QM2XRD",
		// Код вставлен из сообщения вместе с невидимым: перевод строки, табуляция,
		// неразрывный пробел, тире вместо дефиса.
		"K7QM-2XRD\n": "K7QM2XRD", "\tK7QM2XRD\r\n": "K7QM2XRD", "K7QM\u00a02XRD": "K7QM2XRD", "K7QM–2XRD": "K7QM2XRD", "K7QM—2XRD": "K7QM2XRD",
		"К7QM2XRD": "", // кириллическая К
		"K7QM2XR":  "", "K7QM2XRDD": "", "K7QM2XR0": "", "K7QM2XRI": "", "": "",
	} {
		got, ok := NormalizeCode(in)
		if got != want || ok != (want != "") {
			t.Errorf("NormalizeCode(%q) = %q, %v; ждали %q", in, got, ok, want)
		}
	}
}

func TestFormatCode(t *testing.T) {
	if got := FormatCode("K7QM2XRD"); got != "K7QM-2XRD" {
		t.Fatalf("FormatCode = %q", got)
	}
	// Код в том виде, в каком его видит человек, принимается обратно.
	c, _ := NewCode(rand.Reader)
	if got, ok := NormalizeCode(FormatCode(c)); !ok || got != c {
		t.Fatalf("NormalizeCode(FormatCode(%q)) = %q, %v", c, got, ok)
	}
}

func TestHash_DependsOnSecretPurposeAndValue(t *testing.T) {
	a := Hash([]byte("s1"), "code", "X")
	if a == Hash([]byte("s2"), "code", "X") || a == Hash([]byte("s1"), "key", "X") || a == Hash([]byte("s1"), "code", "Y") || len(a) != 64 {
		t.Fatal("хеш не различает секрет, назначение или значение")
	}
	if a != Hash([]byte("s1"), "code", "X") {
		t.Fatal("хеш одного и того же значения меняется")
	}
}

func TestNewDeviceKey(t *testing.T) {
	a, err := NewDeviceKey(rand.Reader)
	b, _ := NewDeviceKey(rand.Reader)
	if err != nil || len(a) != 43 || a == b || strings.ContainsAny(a, "+/=") {
		t.Fatalf("NewDeviceKey = %q, %q, %v", a, b, err)
	}
	if k, err := NewDeviceKey(bytes.NewReader(make([]byte, 10))); err == nil {
		t.Fatalf("случайных байтов не хватило, а ключ выдан: %q", k)
	}
}

func TestValidDeviceID(t *testing.T) {
	for id, want := range map[string]bool{
		strings.Repeat("a", 16):        true,
		strings.Repeat("Z", 64):        true,
		"abcDEF0123456789_-":           true,
		strings.Repeat("a", 15):        false,
		strings.Repeat("a", 65):        false,
		"abcdefgh ijklmnop":            false,
		"abcdefgh/ijklmnop":            false,
		strings.Repeat("a", 16) + "\n": false,
		"":                             false,
	} {
		if got := ValidDeviceID(id); got != want {
			t.Errorf("ValidDeviceID(%q) = %v, ждали %v", id, got, want)
		}
	}
}
