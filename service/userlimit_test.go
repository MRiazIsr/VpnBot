package service

import (
	"testing"
	"vpnbot/database"
)

// Лимит меняется, не трогая счётчик: его в это же время пишет учёт трафика.
func TestSetUserLimit_KeepsConcurrentTraffic(t *testing.T) {
	newTrafficTestDB(t)
	u := database.User{Username: "u", UUID: "x", SubscriptionToken: "t", Status: "expired", TrafficUsed: 10, TrafficLimit: 10}
	database.DB.Create(&u)
	database.DB.Model(&database.User{}).Where("id = ?", u.ID).Update("traffic_used", 15) // пришло после чтения u
	revived, err := SetUserLimit(&u, 20)
	if err != nil || !revived {
		t.Fatalf("revived=%v err=%v", revived, err)
	}
	var got database.User
	database.DB.First(&got, u.ID)
	if got.TrafficUsed != 15 || got.TrafficLimit != 20 || got.Status != "active" {
		t.Errorf("%+v", got)
	}
}
