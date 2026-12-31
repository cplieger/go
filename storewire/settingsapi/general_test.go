package settingsapi_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/settingsapi"
)

// Whoever has set TZ keeps their hour as long as nobody saves another zone.
func TestWithoutATimeZoneTheContainersClockCounts(t *testing.T) {
	const child = "SETTINGSAPI_ZONE_CHILD"
	if os.Getenv(child) != "" {
		if settingsapi.General().Default() != (settingsapi.GeneralSettings{}) {
			t.Fatal("the section has a zone that nobody has chosen")
		}
		at, err := settingsapi.GeneralSettings{}.TimeZone.Location()
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("zone=%s hour=%d;", settingsapi.ZoneName(at), time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC).In(at).Hour())
		return
	}
	for tz, want := range map[string]string{"Europe/Paris": "zone=Europe/Paris hour=14;", "Asia/Tokyo": "zone=Asia/Tokyo hour=21;", "UTC": "zone=UTC hour=12;", "": "zone=UTC hour=12;"} {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWithoutATimeZoneTheContainersClockCounts$") //nolint:gosec // this test itself
		cmd.Env = append(os.Environ(), child+"=1", "TZ="+tz)
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), want) {
			t.Errorf("with TZ=%q: %s, %v, want %s", tz, out, err, want)
		}
	}
}

func TestZoneName(t *testing.T) {
	for zone, want := range map[string]string{
		"Europe/Paris": "Europe/Paris", "UTC": "UTC", "/usr/share/zoneinfo/Asia/Tokyo": "Asia/Tokyo",
		"Local": "", "/etc/clock": "", // no page can do anything with these
	} {
		if name := settingsapi.ZoneName(time.FixedZone(zone, 0)); name != want {
			t.Errorf("ZoneName of %q is %q, want %q", zone, name, want)
		}
	}
}

func TestTheTimeZoneOfAnApp(t *testing.T) {
	general := settingsapi.General()
	all, err := settings.New("test", sealed.NewEphemeral(), httpwire.FieldsRefused, general)
	if err != nil {
		t.Fatal(err)
	}
	set, err := sqlitestore.Create(t.Context(), sqlitestore.Config{Dir: filepath.Join(t.TempDir(), "live"), Version: "test", Files: []sqlitestore.File{{Name: "app", Parts: []sqlitestore.Part{all.Part()}}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = set.Close(context.Background()) })
	db, err := set.DB("app")
	if err != nil {
		t.Fatal(err)
	}
	summer := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	for name, hour := range map[settingsapi.TimeZone]int{"Europe/Paris": 14, "UTC": 12, "America/New_York": 8, "": summer.In(time.Local).Hour(), "Local": -1, "Paris": -1, "../UTC": -1, "/etc/localtime": -1} {
		err := db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			was, err := general.Stored(ctx, tx)
			if err == nil {
				_, err = general.Set(ctx, tx, "ada", settings.Input[settingsapi.GeneralSettings]{Tag: was.Tag, Value: settingsapi.GeneralSettings{TimeZone: name}})
			}
			return err
		})
		zone, failed := name.Location()
		if hour < 0 {
			bad, _ := errors.AsType[errcode.FieldErrors](err)
			if len(bad) != 1 || bad[0].Path != "time_zone" || bad[0].Code != errcode.FieldMalformed || failed == nil {
				t.Errorf("%q: the save says %v and the zone %v, want malformed at time_zone", name, err, failed)
			}
			continue
		}
		if err != nil || failed != nil {
			t.Errorf("%q: %v, %v", name, err, failed)
			continue
		}
		if at := summer.In(zone).Hour(); at != hour {
			t.Errorf("noon of UTC is %d o'clock in %q, want %d", at, name, hour)
		}
	}
	long := settingsapi.GeneralSettings{TimeZone: settingsapi.TimeZone(make([]byte, 65))}
	if refused, err := httpwire.FieldsRefused(long); err != nil || len(refused) != 1 {
		t.Errorf("a name of 65 bytes: %v, %v", refused, err)
	}
}
