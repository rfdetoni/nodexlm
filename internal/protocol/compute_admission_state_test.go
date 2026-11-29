package protocol

import (
	"testing"
	"time"
)

func TestComputeAdmissionCooldown(t *testing.T) {
	var admission ComputeAdmission
	start := time.Unix(100, 0)
	hot, moderate, cool := 3, 2, 1
	low, marginal, safe := 15, 16, 20
	charging, discharging := true, false
	for _, tc := range []struct {
		seconds int
		d       Device
		want    string
	}{
		{0, Device{}, ""},
		{1, Device{ThermalStatus: &hot, BatteryPercent: &low, Charging: &discharging}, "thermal_limit"},
		{2, Device{ThermalStatus: &moderate, BatteryPercent: &marginal, Charging: &discharging}, "thermal_cooldown"},
		{3, Device{ThermalStatus: &cool, BatteryPercent: &safe, Charging: &discharging}, "thermal_cooldown"},
		{20, Device{}, "thermal_cooldown"},
		{25, Device{ThermalStatus: &cool, BatteryPercent: &safe, Charging: &discharging}, "thermal_cooldown"},
		{54, Device{ThermalStatus: &cool, BatteryPercent: &safe, Charging: &discharging}, "thermal_cooldown"},
		{55, Device{ThermalStatus: &cool, BatteryPercent: &marginal, Charging: &discharging}, "battery_cooldown"},
		{56, Device{Charging: &charging}, "battery_cooldown"},
		{86, Device{Charging: &charging}, ""},
	} {
		admission.Observe(tc.d, start.Add(time.Duration(tc.seconds)*time.Second))
		if got := admission.Reason(tc.d); got != tc.want {
			t.Fatalf("at %ds: got %q, want %q", tc.seconds, got, tc.want)
		}
	}
}

func TestComputeAdmissionRecoveryRequiresFreshReports(t *testing.T) {
	var admission ComputeAdmission
	start := time.Unix(100, 0)
	hot, cool := 3, 0
	admission.Observe(Device{ThermalStatus: &hot}, start)
	d := Device{ThermalStatus: &cool}
	admission.Observe(d, start.Add(time.Second))
	if got := admission.Reason(d); got != "thermal_cooldown" {
		t.Fatal(got)
	}
	admission.Observe(d, start.Add(100*time.Second))
	if got := admission.Reason(d); got != "thermal_cooldown" {
		t.Fatal("stale sample cleared cooldown", got)
	}
	admission.Observe(d, start.Add(99*time.Second))
	admission.Observe(d, start.Add(128*time.Second))
	if got := admission.Reason(d); got != "thermal_cooldown" {
		t.Fatal("clock reversal cleared cooldown", got)
	}
	admission.Observe(d, start.Add(129*time.Second))
	if got := admission.Reason(d); got != "" {
		t.Fatal(got)
	}
}
