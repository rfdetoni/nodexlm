package protocol

import "time"

// ComputeAdmissionReason is a conservative policy for new work only. Unknown
// telemetry must not be mistaken for a hot or discharged device.
func ComputeAdmissionReason(d Device) string {
	if d.ThermalStatus != nil && *d.ThermalStatus >= 3 {
		return "thermal_limit"
	}
	if d.BatteryPercent != nil && d.Charging != nil && !*d.Charging && *d.BatteryPercent <= 15 {
		return "battery_limit"
	}
	return ""
}

const (
	admissionCooldown  = 30 * time.Second
	admissionSampleGap = 65 * time.Second
)

// ComputeAdmission tracks safety limits for new work. It must be updated once
// per fresh authenticated report, under the owner's lock. A missing reading
// never opens a previously blocked limit or counts toward recovery.
type ComputeAdmission struct {
	thermal admissionLimit
	battery admissionLimit
}

type admissionLimit struct {
	blocked   bool
	safeSince time.Time
	lastSafe  time.Time
}

func (l *admissionLimit) observe(now time.Time, unsafe, safe bool) {
	if unsafe {
		*l = admissionLimit{blocked: true}
		return
	}
	if !l.blocked {
		return
	}
	if !safe {
		*l = admissionLimit{blocked: true}
		return
	}
	if l.lastSafe.IsZero() || now.Before(l.lastSafe) || now.Sub(l.lastSafe) >= admissionSampleGap {
		l.safeSince = now
	}
	l.lastSafe = now
	if now.Sub(l.safeSince) >= admissionCooldown {
		*l = admissionLimit{}
	}
}

func (a *ComputeAdmission) Observe(d Device, now time.Time) {
	a.thermal.observe(now, d.ThermalStatus != nil && *d.ThermalStatus >= 3,
		d.ThermalStatus != nil && *d.ThermalStatus <= 1)
	a.battery.observe(now,
		d.Charging != nil && !*d.Charging && d.BatteryPercent != nil && *d.BatteryPercent <= 15,
		d.Charging != nil && (*d.Charging || d.BatteryPercent != nil && *d.BatteryPercent >= 20))
}

func (a *ComputeAdmission) Reason(d Device) string {
	if reason := ComputeAdmissionReason(d); reason != "" {
		return reason
	}
	if a.thermal.blocked {
		return "thermal_cooldown"
	}
	if a.battery.blocked {
		return "battery_cooldown"
	}
	return ""
}
