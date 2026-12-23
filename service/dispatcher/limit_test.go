package dispatcher

import (
	"testing"
	"time"
)

func TestFailCap(t *testing.T) {
	c := NewFailCap(20, time.Minute)
	if c.Blocked(t0) {
		t.Fatal("без неудач вход закрыт")
	}
	for i := 0; i < 19; i++ {
		c.Fail(t0.Add(time.Duration(i) * time.Second))
	}
	if c.Blocked(t0.Add(20 * time.Second)) {
		t.Fatal("19 неудач за минуту вход закрывать не должны")
	}
	c.Fail(t0.Add(20 * time.Second))
	if !c.Blocked(t0.Add(21*time.Second)) || !c.Blocked(t0.Add(59*time.Second)) {
		t.Fatal("20 неудач за минуту: вход должен быть закрыт до конца минуты")
	}
	if c.Blocked(t0.Add(61 * time.Second)) {
		t.Fatal("через минуту вход должен открыться")
	}
	// Новая минута считается с нуля.
	c.Fail(t0.Add(62 * time.Second))
	if c.Blocked(t0.Add(63 * time.Second)) {
		t.Fatal("одна неудача в новой минуте закрыла вход")
	}
}
