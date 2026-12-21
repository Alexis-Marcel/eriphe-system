package main

import (
	"log"
	"time"
)

// A tool that keeps failing on a device goes to another one, the way a
// cluster's scheduler does it (Pacemaker's failure-timeout, Nomad's
// rescheduling): the device is avoided for a while, not for good, and
// longer each time the tool fails there again; once that while is over
// the device is a candidate again, and the tool goes back to it if it is
// the better one (placeServices). Avoided is a penalty, not a ban: when no
// other device is online, the tool waits on the one it failed on, its
// restarts spaced out by the device, rather than for a machine that is off.

// avoidFirst is how long a device is avoided after a tool first fails
// there; each new failure there makes it avoidFactor times longer, up to
// avoidMax.
const (
	avoidFirst  = 5 * time.Minute
	avoidFactor = 3
	avoidMax    = time.Hour
)

// avoidance is the device a tool kept failing on: avoided until until,
// after strikes moves away from it in a row.
type avoidance struct {
	device  string
	strikes int
	until   time.Time
}

// avoidFor is how long a device is avoided after strikes moves away from it.
func avoidFor(strikes int) time.Duration {
	d := avoidFirst
	for i := 1; i < strikes && d < avoidMax; i++ {
		d *= avoidFactor
	}
	return min(d, avoidMax)
}

// avoid records that a tool is moved away from a device it kept failing on.
func (c *core) avoid(name, device string) time.Duration {
	strikes := 1
	if v, ok := c.failedOn.Load(name); ok && v.(avoidance).device == device {
		strikes = v.(avoidance).strikes + 1
	}
	d := avoidFor(strikes)
	c.failedOn.Store(name, avoidance{device: device, strikes: strikes, until: time.Now().Add(d)})
	return d
}

// avoided is the device a tool kept failing on while it is still avoided.
func (c *core) avoided(name string) string {
	v, ok := c.failedOn.Load(name)
	if !ok || !time.Now().Before(v.(avoidance).until) {
		return ""
	}
	return v.(avoidance).device
}

// serviceRuns forgets a device's failures once the tool runs there.
func (c *core) serviceRuns(name, device string) {
	if v, ok := c.failedOn.Load(name); ok && v.(avoidance).device == device {
		c.failedOn.Delete(name)
		log.Printf("service %s runs on %s again", name, device)
	}
}
