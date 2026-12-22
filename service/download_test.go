package service

import (
	"strings"
	"testing"
)

// Команда установки обязана сверить сумму архива до того, как его распакует.
func assertVerifiedBeforeUnpack(t *testing.T, cmd, sum string) {
	t.Helper()
	check := strings.Index(cmd, "echo '"+sum+"  ")
	verify := strings.Index(cmd, "sha256sum -c -")
	unpack := strings.Index(cmd, "tar -xzf")
	if check < 0 || verify < 0 || unpack < 0 {
		t.Fatalf("нет сверки суммы или распаковки: %s", cmd)
	}
	if !(check < verify && verify < unpack) {
		t.Fatalf("распаковка идёт раньше сверки суммы: %s", cmd)
	}
	if strings.Contains(cmd, "| tar") {
		t.Fatalf("архив распаковывается из потока, сверить сумму нельзя: %s", cmd)
	}
}

func TestTelemtDownloadCmd_PinnedReleaseWithChecksum(t *testing.T) {
	cmd, err := telemtDownloadCmd("x86_64", "musl")
	if err != nil {
		t.Fatal(err)
	}
	wantURL := "https://github.com/telemt/telemt/releases/download/" + TelemtPinnedVersion + "/telemt-x86_64-linux-musl.tar.gz"
	if !strings.Contains(cmd, wantURL) {
		t.Fatalf("нужен закреплённый выпуск %s, команда: %s", wantURL, cmd)
	}
	assertVerifiedBeforeUnpack(t, cmd, telemtSHA256["x86_64-linux-musl"])
}

func TestTelemtDownloadCmd_ChecksumMatchesVariant(t *testing.T) {
	gnu, err := telemtDownloadCmd("x86_64", "gnu")
	if err != nil {
		t.Fatal(err)
	}
	assertVerifiedBeforeUnpack(t, gnu, telemtSHA256["x86_64-linux-gnu"])
	if strings.Contains(gnu, telemtSHA256["x86_64-linux-musl"]) {
		t.Fatal("для gnu-сборки подставлена сумма musl-сборки")
	}
}

// Без известной суммы скачивать нельзя: иначе проверка молча исчезает.
func TestTelemtDownloadCmd_UnknownArchRefused(t *testing.T) {
	if cmd, err := telemtDownloadCmd("riscv64", "gnu"); err == nil {
		t.Fatalf("ожидалась ошибка, получена команда: %s", cmd)
	}
}

// Сбой загрузки или сверки не должен оставлять telemt остановленным:
// сначала проверенный бинарник, потом остановка службы.
func TestTelemtUpgradeScript_VerifiesBeforeStop(t *testing.T) {
	script, err := telemtUpgradeScript("x86_64")
	if err != nil {
		t.Fatal(err)
	}
	verify := strings.Index(script, "sha256sum -c -")
	stop := strings.Index(script, "systemctl stop telemt")
	if verify < 0 || stop < 0 {
		t.Fatalf("нет сверки суммы или остановки службы: %s", script)
	}
	if verify > stop {
		t.Fatalf("служба останавливается раньше сверки суммы: %s", script)
	}
}

func TestSingboxDownloadCmd_Checksum(t *testing.T) {
	cmd := singboxDownloadCmd()
	if !strings.Contains(cmd, "/releases/download/v"+SingboxRuVDSVersion+"/") {
		t.Fatalf("нужен закреплённый выпуск: %s", cmd)
	}
	assertVerifiedBeforeUnpack(t, cmd, SingboxRuVDSSHA256)
}

func TestPinnedChecksumsAreSHA256(t *testing.T) {
	sums := map[string]string{"sing-box": SingboxRuVDSSHA256}
	for k, v := range telemtSHA256 {
		sums["telemt "+k] = v
	}
	for name, sum := range sums {
		if len(sum) != 64 || strings.Trim(sum, "0123456789abcdef") != "" {
			t.Errorf("%s: это не sha256: %q", name, sum)
		}
	}
}
