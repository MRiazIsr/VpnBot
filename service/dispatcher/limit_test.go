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

func TestKeyCap(t *testing.T) {
	c := NewKeyCap(3, time.Hour)
	for i := 0; i < 3; i++ {
		if !c.Allow("a", t0.Add(time.Duration(i)*time.Minute)) {
			t.Fatalf("событие %d в пределе, а отказано", i+1)
		}
	}
	if c.Allow("a", t0.Add(10*time.Minute)) || c.Allow("a", t0.Add(59*time.Minute)) {
		t.Fatal("четвёртое событие за час прошло")
	}
	// Предел у каждого ключа свой.
	if !c.Allow("b", t0.Add(10*time.Minute)) {
		t.Fatal("предел одного ключа задел другой")
	}
	// Отказы окно не продлевают: через час после первого события ключ свободен.
	if !c.Allow("a", t0.Add(61*time.Minute)) {
		t.Fatal("через час предел должен отпустить")
	}
	// Просроченные записи не копятся.
	c.Allow("c", t0.Add(3*time.Hour))
	if n := len(c.entries); n != 1 {
		t.Errorf("записей в памяти %d, ждали 1", n)
	}
}
