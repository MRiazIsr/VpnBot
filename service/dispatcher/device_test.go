package dispatcher

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"vpnbot/database"
)

var (
	testSecret = []byte("0123456789abcdef0123456789abcdef")
	t0         = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
)

const (
	devA = "device-aaaaaaaaaaaa"
	devB = "device-bbbbbbbbbbbb"
)

// testDB — база в файле, как боевая: общая память SQLite на одновременной
// записи отвечает «table is locked», и тест одновременного входа был бы о другом.
func testDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "test.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&database.User{}, &database.AppDevice{}, &database.AppLoginCode{}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return db
}

func seedUser(t *testing.T, db *gorm.DB, name string) database.User {
	t.Helper()
	u := database.User{UUID: "uuid-" + name, Username: name, Status: "active", SubscriptionToken: "tok-" + name}
	if err := db.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	return u
}

// login — код и вход одним шагом; возвращает ключ устройства.
func login(t *testing.T, db *gorm.DB, userID uint, deviceID string, now time.Time) string {
	t.Helper()
	code, err := IssueCode(db, testSecret, userID, CodeTTLBot, now)
	if err != nil {
		t.Fatalf("IssueCode: %v", err)
	}
	key, err := Login(db, testSecret, code, deviceID, Meta{Model: "Pixel 8", AppVersion: "1.0.0"}, now)
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	return key
}

func TestLogin_IssuesKeyAndAuthFindsUser(t *testing.T) {
	db := testDB(t)
	user := seedUser(t, db, "one")
	code, err := IssueCode(db, testSecret, user.ID, CodeTTLBot, t0)
	if err != nil || len(code) != 8 {
		t.Fatalf("IssueCode = %q, %v", code, err)
	}

	// Человек набирает код так, как видит его в боте, и не следит за регистром.
	typed := strings.ToLower(FormatCode(code))
	key, err := Login(db, testSecret, typed, devA, Meta{Model: "Pixel 8\n<b>", AppVersion: strings.Repeat("9", 40)}, t0.Add(time.Minute))
	if err != nil || len(key) != 43 {
		t.Fatalf("Login = %q, %v", key, err)
	}

	dev, got, err := Auth(db, testSecret, key, t0.Add(2*time.Minute))
	if err != nil || got.ID != user.ID || dev.UserID != user.ID || dev.Fingerprint != devA {
		t.Fatalf("Auth = %+v, %+v, %v", dev, got, err)
	}
	if dev.Model != "Pixel 8 <b>" || len(dev.AppVersion) != 24 {
		t.Errorf("сведения об устройстве не почищены: %q, %q", dev.Model, dev.AppVersion)
	}
	if n := Devices(db, user.ID); n != 1 {
		t.Errorf("Devices = %d, ждали 1", n)
	}

	other := "A" + key[1:] // тот же ключ с другим первым знаком
	if key[0] == 'A' {
		other = "B" + key[1:]
	}
	for name, k := range map[string]string{"пустой": "", "чужой": other, "мусор": "что угодно"} {
		if _, _, err := Auth(db, testSecret, k, t0); !errors.Is(err, ErrNoDevice) {
			t.Errorf("ключ %s: %v, ждали ErrNoDevice", name, err)
		}
	}
	if _, _, err := Auth(db, []byte("другой секрет, тоже длиннее 32 байт"), key, t0); !errors.Is(err, ErrNoDevice) {
		t.Errorf("ключ принят с другим секретом: %v", err)
	}

	// Человека удалили из панели: его устройства больше нет.
	db.Delete(&user)
	if _, _, err := Auth(db, testSecret, key, t0); !errors.Is(err, ErrNoDevice) {
		t.Errorf("удалённый пользователь: %v, ждали ErrNoDevice", err)
	}
}

func TestLogin_WrongExpiredUsedCode(t *testing.T) {
	db := testDB(t)
	user := seedUser(t, db, "one")

	if _, err := Login(db, testSecret, "AAAAAAAA", devA, Meta{}, t0); !errors.Is(err, ErrBadCode) {
		t.Errorf("неверный код: %v, ждали ErrBadCode", err)
	}
	if _, err := Login(db, testSecret, "не код", devA, Meta{}, t0); !errors.Is(err, ErrBadCode) {
		t.Errorf("не код: %v, ждали ErrBadCode", err)
	}

	expired, _ := IssueCode(db, testSecret, user.ID, CodeTTLDevice, t0)
	if _, err := Login(db, testSecret, expired, devA, Meta{}, t0.Add(16*time.Minute)); !errors.Is(err, ErrBadCode) {
		t.Errorf("истёкший код: %v, ждали ErrBadCode", err)
	}
	if n := Devices(db, user.ID); n != 0 {
		t.Fatalf("после отказов устройств %d, ждали 0", n)
	}

	// Негодный отпечаток код не тратит.
	code, _ := IssueCode(db, testSecret, user.ID, CodeTTLBot, t0)
	if _, err := Login(db, testSecret, code, "short", Meta{}, t0); !errors.Is(err, ErrNoDevice) {
		t.Errorf("негодный отпечаток: %v, ждали ErrNoDevice", err)
	}
	if _, err := Login(db, testSecret, code, devA, Meta{}, t0); err != nil {
		t.Fatalf("код потрачен отказом: %v", err)
	}
	if _, err := Login(db, testSecret, code, devB, Meta{}, t0); !errors.Is(err, ErrBadCode) {
		t.Errorf("использованный код: %v, ждали ErrBadCode", err)
	}
	if n := Devices(db, user.ID); n != 1 {
		t.Errorf("использованный код добавил устройство: их %d", n)
	}
}

// Review Focus 1: два входа с одним кодом одновременно — проходит ровно один.
func TestLogin_CodeIsSingleUse_Concurrent(t *testing.T) {
	db := testDB(t)
	user := seedUser(t, db, "one")
	code, _ := IssueCode(db, testSecret, user.ID, CodeTTLBot, t0)

	const n = 8
	errs := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, errs[i] = Login(db, testSecret, code, fmt.Sprintf("device-%012d", i), Meta{}, t0)
		}(i)
	}
	close(start)
	wg.Wait()

	won := 0
	for i, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, ErrBadCode):
			t.Errorf("вход %d: %v, ждали успех или ErrBadCode", i, err)
		}
	}
	if won != 1 || Devices(db, user.ID) != 1 {
		t.Fatalf("успешных входов %d, устройств %d; ждали по одному", won, Devices(db, user.ID))
	}
}

// Review Focus 3: SQLite сравнивает времена как строки. Код, выданный по
// московским часам, должен истечь вовремя, по каким бы часам его ни проверяли.
func TestLogin_ExpiryWithNonUTCClock(t *testing.T) {
	msk := time.FixedZone("MSK", 3*60*60)
	for name, c := range map[string]struct{ issue, check *time.Location }{
		"всё по Москве":             {msk, msk},
		"выдан по Москве, вход UTC": {msk, time.UTC},
		"выдан по UTC, вход Москва": {time.UTC, msk},
	} {
		db := testDB(t)
		user := seedUser(t, db, "one")
		alive, _ := IssueCode(db, testSecret, user.ID, CodeTTLDevice, t0.In(c.issue))
		dead, _ := IssueCode(db, testSecret, user.ID, CodeTTLDevice, t0.In(c.issue))

		if _, err := Login(db, testSecret, alive, devA, Meta{}, t0.Add(14*time.Minute).In(c.check)); err != nil {
			t.Errorf("%s: через 14 минут код не принят: %v", name, err)
		}
		if _, err := Login(db, testSecret, dead, devB, Meta{}, t0.Add(16*time.Minute).In(c.check)); !errors.Is(err, ErrBadCode) {
			t.Errorf("%s: через 16 минут код принят: %v", name, err)
		}
	}
}

func TestLogin_SameDeviceGetsNewKey(t *testing.T) {
	db := testDB(t)
	user := seedUser(t, db, "one")
	oldKey := login(t, db, user.ID, devA, t0)
	newKey := login(t, db, user.ID, devA, t0.Add(time.Hour))

	if n := Devices(db, user.ID); n != 1 {
		t.Errorf("Devices = %d, ждали 1", n)
	}
	if _, _, err := Auth(db, testSecret, oldKey, t0.Add(time.Hour)); !errors.Is(err, ErrNoDevice) {
		t.Errorf("старый ключ: %v, ждали ErrNoDevice", err)
	}
	if _, _, err := Auth(db, testSecret, newKey, t0.Add(time.Hour)); err != nil {
		t.Errorf("новый ключ: %v", err)
	}
}

func TestLogin_DeviceMovesToOtherAccount(t *testing.T) {
	db := testDB(t)
	first, second := seedUser(t, db, "one"), seedUser(t, db, "two")
	oldKey := login(t, db, first.ID, devA, t0)
	newKey := login(t, db, second.ID, devA, t0.Add(time.Hour))

	if a, b := Devices(db, first.ID), Devices(db, second.ID); a != 0 || b != 1 {
		t.Errorf("устройств у первого %d, у второго %d; ждали 0 и 1", a, b)
	}
	if _, _, err := Auth(db, testSecret, oldKey, t0.Add(time.Hour)); !errors.Is(err, ErrNoDevice) {
		t.Errorf("ключ прежней записи: %v, ждали ErrNoDevice", err)
	}
	if _, got, err := Auth(db, testSecret, newKey, t0.Add(time.Hour)); err != nil || got.ID != second.ID {
		t.Errorf("новый ключ: пользователь %d, %v", got.ID, err)
	}
}

func TestRestore_KnownAndUnknownFingerprint(t *testing.T) {
	db := testDB(t)
	user := seedUser(t, db, "one")
	oldKey := login(t, db, user.ID, devA, t0)

	newKey, err := Restore(db, testSecret, devA, Meta{Model: "Pixel 9", AppVersion: "1.1.0"}, t0.Add(time.Hour))
	if err != nil || newKey == oldKey || len(newKey) != 43 {
		t.Fatalf("Restore = %q, %v", newKey, err)
	}
	if _, _, err := Auth(db, testSecret, oldKey, t0.Add(time.Hour)); !errors.Is(err, ErrNoDevice) {
		t.Errorf("старый ключ: %v, ждали ErrNoDevice", err)
	}
	dev, got, err := Auth(db, testSecret, newKey, t0.Add(time.Hour))
	if err != nil || got.ID != user.ID || dev.Model != "Pixel 9" || Devices(db, user.ID) != 1 {
		t.Errorf("новый ключ: %+v, пользователь %d, %v", dev, got.ID, err)
	}

	for name, id := range map[string]string{"неизвестный": devB, "негодный": "short"} {
		if _, err := Restore(db, testSecret, id, Meta{}, t0); !errors.Is(err, ErrNoDevice) {
			t.Errorf("%s отпечаток: %v, ждали ErrNoDevice", name, err)
		}
	}

	// После выхода отпечаток учётную запись не возвращает: нужен новый код.
	if err := Logout(db, dev.ID, t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(db, testSecret, devA, Meta{}, t0.Add(3*time.Hour)); !errors.Is(err, ErrNoDevice) {
		t.Errorf("отозванное устройство: %v, ждали ErrNoDevice", err)
	}
}

func TestLogout_RevokesKey(t *testing.T) {
	db := testDB(t)
	user := seedUser(t, db, "one")
	key := login(t, db, user.ID, devA, t0)
	dev, _, err := Auth(db, testSecret, key, t0)
	if err != nil {
		t.Fatal(err)
	}
	if err := Logout(db, dev.ID, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Auth(db, testSecret, key, t0.Add(2*time.Minute)); !errors.Is(err, ErrNoDevice) {
		t.Errorf("после выхода: %v, ждали ErrNoDevice", err)
	}
	if n := Devices(db, user.ID); n != 0 {
		t.Errorf("Devices = %d, ждали 0", n)
	}
}

// Auth зовётся на каждый запрос приложения: писать в базу на каждый — лишнее.
func TestAuth_TouchesLastSeenHourly(t *testing.T) {
	db := testDB(t)
	user := seedUser(t, db, "one")
	key := login(t, db, user.ID, devA, t0)

	seen := func(now time.Time) time.Time {
		t.Helper()
		if _, _, err := Auth(db, testSecret, key, now); err != nil {
			t.Fatal(err)
		}
		var dev database.AppDevice
		db.First(&dev)
		return dev.LastSeenAt
	}
	if got := seen(t0.Add(59 * time.Minute)); !got.Equal(t0) {
		t.Errorf("через 59 минут last_seen_at = %v, ждали время входа", got)
	}
	if got, want := seen(t0.Add(61*time.Minute)), t0.Add(61*time.Minute); !got.Equal(want) {
		t.Errorf("через 61 минуту last_seen_at = %v, ждали %v", got, want)
	}
}

func TestIssueCode_CleansOldCodes(t *testing.T) {
	db := testDB(t)
	user, other := seedUser(t, db, "one"), seedUser(t, db, "two")

	used, _ := IssueCode(db, testSecret, user.ID, CodeTTLBot, t0)
	if _, err := Login(db, testSecret, used, devA, Meta{}, t0); err != nil {
		t.Fatal(err)
	}
	IssueCode(db, testSecret, user.ID, CodeTTLDevice, t0)         // истечёт
	live, _ := IssueCode(db, testSecret, user.ID, CodeTTLBot, t0) // живой
	IssueCode(db, testSecret, other.ID, CodeTTLDevice, t0)        // чужой истёкший: не трогаем
	fresh, _ := IssueCode(db, testSecret, user.ID, CodeTTLBot, t0.Add(time.Hour))

	var mine, others int64
	db.Model(&database.AppLoginCode{}).Where("user_id = ?", user.ID).Count(&mine)
	db.Model(&database.AppLoginCode{}).Where("user_id = ?", other.ID).Count(&others)
	if mine != 2 || others != 1 {
		t.Fatalf("кодов у пользователя %d, у другого %d; ждали 2 и 1", mine, others)
	}
	for name, code := range map[string]string{"живой": live, "новый": fresh} {
		if _, err := Login(db, testSecret, code, devA, Meta{}, t0.Add(time.Hour)); err != nil {
			t.Errorf("%s код не принят: %v", name, err)
		}
	}
}

// Global Constraints: код и ключ в базе лежат только хешем.
func TestStoredValuesAreHashes(t *testing.T) {
	db := testDB(t)
	user := seedUser(t, db, "one")
	code, _ := IssueCode(db, testSecret, user.ID, CodeTTLBot, t0)
	key, err := Login(db, testSecret, code, devA, Meta{}, t0)
	if err != nil {
		t.Fatal(err)
	}
	spare, _ := IssueCode(db, testSecret, user.ID, CodeTTLBot, t0)

	cells := 0
	for _, table := range []string{"app_login_codes", "app_devices"} {
		var rows []map[string]any
		if err := db.Table(table).Find(&rows).Error; err != nil || len(rows) == 0 {
			t.Fatalf("%s: %d строк, %v", table, len(rows), err)
		}
		for _, row := range rows {
			for col, v := range row {
				cells++
				s := fmt.Sprint(v)
				if strings.Contains(s, code) || strings.Contains(s, spare) || strings.Contains(s, key) {
					t.Errorf("%s.%s хранит код или ключ открытым текстом", table, col)
				}
			}
		}
	}
	if cells == 0 {
		t.Fatal("проверять было нечего")
	}
}
