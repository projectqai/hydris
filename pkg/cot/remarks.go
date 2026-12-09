package cot

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	pb "github.com/projectqai/proto/go"
)

// What an entity knows beyond its position and symbol goes into CoT
// <remarks>, which ATAK shows in a marker's or shape's details: its
// measurements (MetricComponent) and, for a detection, what detected it.

// unitSymbols are the display symbols of the metric units.
var unitSymbols = map[pb.MetricUnit]string{
	pb.MetricUnit_MetricUnitCelsius:                 "°C",
	pb.MetricUnit_MetricUnitFahrenheit:              "°F",
	pb.MetricUnit_MetricUnitKelvin:                  "K",
	pb.MetricUnit_MetricUnitHectopascal:             "hPa",
	pb.MetricUnit_MetricUnitPsi:                     "psi",
	pb.MetricUnit_MetricUnitBar:                     "bar",
	pb.MetricUnit_MetricUnitMillibar:                "mbar",
	pb.MetricUnit_MetricUnitInHg:                    "inHg",
	pb.MetricUnit_MetricUnitPercent:                 "%",
	pb.MetricUnit_MetricUnitRatio:                   "",
	pb.MetricUnit_MetricUnitVolt:                    "V",
	pb.MetricUnit_MetricUnitMillivolt:               "mV",
	pb.MetricUnit_MetricUnitAmpere:                  "A",
	pb.MetricUnit_MetricUnitMilliampere:             "mA",
	pb.MetricUnit_MetricUnitWatt:                    "W",
	pb.MetricUnit_MetricUnitKilowatt:                "kW",
	pb.MetricUnit_MetricUnitWattHour:                "Wh",
	pb.MetricUnit_MetricUnitKilowattHour:            "kWh",
	pb.MetricUnit_MetricUnitHertz:                   "Hz",
	pb.MetricUnit_MetricUnitKilohertz:               "kHz",
	pb.MetricUnit_MetricUnitMegahertz:               "MHz",
	pb.MetricUnit_MetricUnitOhm:                     "Ω",
	pb.MetricUnit_MetricUnitMeter:                   "m",
	pb.MetricUnit_MetricUnitKilometer:               "km",
	pb.MetricUnit_MetricUnitFoot:                    "ft",
	pb.MetricUnit_MetricUnitNauticalMile:            "NM",
	pb.MetricUnit_MetricUnitMeterPerSecond:          "m/s",
	pb.MetricUnit_MetricUnitKnot:                    "kn",
	pb.MetricUnit_MetricUnitKilometerPerHour:        "km/h",
	pb.MetricUnit_MetricUnitMeterPerSecondSquared:   "m/s²",
	pb.MetricUnit_MetricUnitSquareMeter:             "m²",
	pb.MetricUnit_MetricUnitSquareKilometer:         "km²",
	pb.MetricUnit_MetricUnitLux:                     "lx",
	pb.MetricUnit_MetricUnitDecibel:                 "dB",
	pb.MetricUnit_MetricUnitDecibelA:                "dBA",
	pb.MetricUnit_MetricUnitBitPerSecond:            "bit/s",
	pb.MetricUnit_MetricUnitKilobitPerSecond:        "kbit/s",
	pb.MetricUnit_MetricUnitMegabitPerSecond:        "Mbit/s",
	pb.MetricUnit_MetricUnitKilobytePerSecond:       "kB/s",
	pb.MetricUnit_MetricUnitByte:                    "B",
	pb.MetricUnit_MetricUnitKilobyte:                "kB",
	pb.MetricUnit_MetricUnitMegabyte:                "MB",
	pb.MetricUnit_MetricUnitGigabyte:                "GB",
	pb.MetricUnit_MetricUnitPartsPerMillion:         "ppm",
	pb.MetricUnit_MetricUnitMicrogramPerCubicMeter:  "µg/m³",
	pb.MetricUnit_MetricUnitBecquerelPerCubicMeter:  "Bq/m³",
	pb.MetricUnit_MetricUnitNanosievert:             "nSv",
	pb.MetricUnit_MetricUnitNanosievertPerHour:      "nSv/h",
	pb.MetricUnit_MetricUnitMicrosievert:            "µSv",
	pb.MetricUnit_MetricUnitMicrosievertPerHour:     "µSv/h",
	pb.MetricUnit_MetricUnitMillisievert:            "mSv",
	pb.MetricUnit_MetricUnitMillisievertPerHour:     "mSv/h",
	pb.MetricUnit_MetricUnitSievert:                 "Sv",
	pb.MetricUnit_MetricUnitSievertPerHour:          "Sv/h",
	pb.MetricUnit_MetricUnitNanogray:                "nGy",
	pb.MetricUnit_MetricUnitNanograyPerHour:         "nGy/h",
	pb.MetricUnit_MetricUnitMicrogray:               "µGy",
	pb.MetricUnit_MetricUnitMicrograyPerHour:        "µGy/h",
	pb.MetricUnit_MetricUnitMilligray:               "mGy",
	pb.MetricUnit_MetricUnitMilligrayPerHour:        "mGy/h",
	pb.MetricUnit_MetricUnitGray:                    "Gy",
	pb.MetricUnit_MetricUnitGrayPerHour:             "Gy/h",
	pb.MetricUnit_MetricUnitCentigray:               "cGy",
	pb.MetricUnit_MetricUnitCountsPerSecond:         "cps",
	pb.MetricUnit_MetricUnitPartsPerBillion:         "ppb",
	pb.MetricUnit_MetricUnitMilligramPerCubicMeter:  "mg/m³",
	pb.MetricUnit_MetricUnitMicrogramPerSquareMeter: "µg/m²",
	pb.MetricUnit_MetricUnitBin:                     "",
	pb.MetricUnit_MetricUnitMillimeter:              "mm",
	pb.MetricUnit_MetricUnitMillimeterPerHour:       "mm/h",
	pb.MetricUnit_MetricUnitDegree:                  "°",
	pb.MetricUnit_MetricUnitRadian:                  "rad",
	pb.MetricUnit_MetricUnitMillisecond:             "ms",
	pb.MetricUnit_MetricUnitSecond:                  "s",
	pb.MetricUnit_MetricUnitMinute:                  "min",
	pb.MetricUnit_MetricUnitHour:                    "h",
	pb.MetricUnit_MetricUnitKilogram:                "kg",
	pb.MetricUnit_MetricUnitGram:                    "g",
	pb.MetricUnit_MetricUnitPound:                   "lb",
	pb.MetricUnit_MetricUnitLiter:                   "L",
	pb.MetricUnit_MetricUnitMilliliter:              "mL",
	pb.MetricUnit_MetricUnitCubicMeter:              "m³",
	pb.MetricUnit_MetricUnitGallon:                  "gal",
	pb.MetricUnit_MetricUnitBeatsPerMinute:          "bpm",
	pb.MetricUnit_MetricUnitCount:                   "",
	pb.MetricUnit_MetricUnitLiterPerMinute:          "L/min",
	pb.MetricUnit_MetricUnitCubicMeterPerHour:       "m³/h",
	pb.MetricUnit_MetricUnitDecibelMilliwatt:        "dBm",
	pb.MetricUnit_MetricUnitWattPerSquareMeter:      "W/m²",
}

// unitSymbol is a unit's display symbol; a unit added to the proto later
// shows by its name until it gets one.
func unitSymbol(u pb.MetricUnit) string {
	if s, ok := unitSymbols[u]; ok {
		return s
	}
	if u == pb.MetricUnit_MetricUnitUnspecified {
		return ""
	}
	return strings.TrimPrefix(u.String(), "MetricUnit")
}

// metricName is what a metric measures: its label, else its kind.
func metricName(m *pb.Metric) string {
	if l := m.GetLabel(); l != "" {
		return l
	}
	if k := m.GetKind(); k != pb.MetricKind_MetricKindUnspecified {
		return strings.TrimPrefix(k.String(), "MetricKind")
	}
	return "Value"
}

func metricValue(m *pb.Metric) (string, bool) {
	switch v := m.Val.(type) {
	case *pb.Metric_Double:
		return strconv.FormatFloat(v.Double, 'g', 6, 64), true
	case *pb.Metric_Float:
		return strconv.FormatFloat(float64(v.Float), 'g', 6, 32), true
	case *pb.Metric_Sint64:
		return strconv.FormatInt(v.Sint64, 10), true
	case *pb.Metric_Uint64:
		return strconv.FormatUint(v.Uint64, 10), true
	}
	return "", false
}

// metricLine renders one metric, e.g. "Surface (Temperature): 41 °C [ALARM]".
func metricLine(m *pb.Metric) string {
	val, ok := metricValue(m)
	if !ok {
		return ""
	}
	name := metricName(m)
	if k := m.GetKind(); k != pb.MetricKind_MetricKindUnspecified && m.GetLabel() != "" {
		name += " (" + strings.TrimPrefix(k.String(), "MetricKind") + ")"
	}
	line := name + ": " + val
	if u := unitSymbol(m.GetUnit()); u != "" {
		line += " " + u
	}
	if a := m.GetAlerting(); a != pb.AlertLevel_AlertLevelNone {
		line += " [" + strings.ToUpper(strings.TrimPrefix(a.String(), "AlertLevel")) + "]"
	}
	if t := m.GetMeasuredAt(); t != nil {
		line += " at " + t.AsTime().UTC().Format(time.RFC3339)
	}
	return line
}

// EntityRemarks is what an entity tells beyond position and symbol, as text
// for CoT <remarks>: its detection and its measurements. Empty if nothing.
func EntityRemarks(e *pb.Entity) string {
	var lines []string
	if d := e.GetDetection(); d != nil {
		what := "Detection"
		if c := d.GetClassification(); c != "" { //nolint:staticcheck // still set by producers
			what = c
		}
		if conf := d.GetConfidence(); conf > 0 {
			what += fmt.Sprintf(" (confidence %.0f%%)", conf*100)
		}
		if id := d.GetDetectorEntityId(); id != "" {
			what += ", detected by " + id
		}
		lines = append(lines, what)
	}
	for _, m := range e.GetMetric().GetMetrics() {
		if l := metricLine(m); l != "" {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "\n")
}

// affiliation is an entity's standard identity as the SIDC letter (F, H, N,
// U, P, S, ...): from its symbol, else from its classification.
func affiliation(e *pb.Entity) byte {
	if sidc := e.GetSymbol().GetMilStd2525C(); len(sidc) >= 2 && sidc[1] != '-' && sidc[1] != '*' {
		return strings.ToUpper(sidc[1:2])[0]
	}
	switch e.GetClassification().GetIdentity() { //nolint:staticcheck // the only identity an entity carries
	case pb.ClassificationIdentity_ClassificationIdentityFriend:
		return 'F'
	case pb.ClassificationIdentity_ClassificationIdentityHostile:
		return 'H'
	case pb.ClassificationIdentity_ClassificationIdentityNeutral:
		return 'N'
	case pb.ClassificationIdentity_ClassificationIdentityUnknown:
		return 'U'
	case pb.ClassificationIdentity_ClassificationIdentityPending:
		return 'P'
	case pb.ClassificationIdentity_ClassificationIdentitySuspect:
		return 'S'
	}
	return 0
}

// affiliationColor is the MIL-STD-2525 color of an affiliation, as opaque
// RGB; ok is false where there is none, leaving ATAK's default.
func affiliationColor(aff byte) (rgb uint32, ok bool) {
	switch aff {
	case 'F', 'A', 'D', 'M': // friend, assumed friend, exercise friend/assumed
		return 0x00A8FF, true
	case 'H', 'S', 'J', 'K': // hostile, suspect, joker, faker
		return 0xFF0000, true
	case 'N', 'L': // neutral, exercise neutral
		return 0x00C000, true
	case 'U', 'P', 'W', 'G': // unknown, pending, exercise unknown/pending
		return 0xFFFF00, true
	}
	return 0, false
}

// argb packs a color as ATAK reads it: a signed 32-bit ARGB integer.
func argb(alpha uint8, rgb uint32) int64 {
	return int64(int32(uint32(alpha)<<24 | rgb&0xFFFFFF))
}

// remarksFor is an entity's remarks detail, or nil if it has none.
func remarksFor(e *pb.Entity) *Remarks {
	text := EntityRemarks(e)
	if text == "" {
		return nil
	}
	return &Remarks{Text: text}
}

// detectorLinks links a detection to the entity that detected it.
func detectorLinks(e *pb.Entity) []Link {
	if id := e.GetDetection().GetDetectorEntityId(); id != "" {
		return []Link{{UID: id, Relation: "p-p"}}
	}
	return nil
}
