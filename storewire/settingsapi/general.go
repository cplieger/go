package settingsapi

import (
	"errors"
	"strings"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/sqlitestore/settings"
)

// GeneralSettings is the section "general" of an app that has nothing of its own in it.
type GeneralSettings struct {
	TimeZone TimeZone `json:"time_zone"`
}

// General is that section. An app with more fields there makes a section "general" of its own,
// with a [TimeZone] in the field "time_zone": both names are the same in every app.
func General() *settings.Section[GeneralSettings] {
	return &settings.Section[GeneralSettings]{
		Name:    "general",
		Default: func() GeneralSettings { return GeneralSettings{} }, // for an app that asks each section
		Check:   func(f settings.Findings, v GeneralSettings) { v.TimeZone.Check(f, "time_zone") },
	}
}

// TimeZone is the name of a time zone, such as Europe/Paris. An empty one is the clock of the
// container. An image without time zones needs the package time/tzdata in the app.
type TimeZone string

// Bytes bounds the name.
func (TimeZone) Bytes() (lo, hi int) { return 0, 64 }

// Check refuses a name that is no time zone, for the Check of a section that has it at path.
func (z TimeZone) Check(f settings.Findings, path string) {
	if _, err := z.Location(); err != nil {
		f.Refuse(path, errcode.FieldMalformed, path)
	}
}

// Location is the zone, such as for the Zone of the backups.
func (z TimeZone) Location() (*time.Location, error) {
	switch z {
	case "":
		return time.Local, nil
	case "Local":
		return nil, errors.New("settingsapi: Local is no name of a time zone")
	}
	return time.LoadLocation(string(z))
}

// ZoneName is what an app says as time_zone, such as in status.get, so that a page shows the
// times of the app. It is empty where the container has a clock without a name.
func ZoneName(zone *time.Location) string {
	name := zone.String()
	if _, after, isFile := strings.Cut(name, "/zoneinfo/"); isFile { // as TZ can have it
		name = after
	}
	if name == "Local" || strings.HasPrefix(name, "/") {
		return ""
	}
	return name
}
