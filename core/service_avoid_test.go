package main

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func TestAvoidFor(t *testing.T) {
	for strikes, want := range map[int]time.Duration{1: 5 * time.Minute, 2: 15 * time.Minute, 3: 45 * time.Minute, 4: time.Hour, 9: time.Hour} {
		if got := avoidFor(strikes); got != want {
			t.Errorf("avoidFor(%d) = %s, want %s", strikes, got, want)
		}
	}
}

// A tool that keeps failing on the machine that never sleeps goes to another
// one for a while, longer each time, then back; once it runs there its
// failures are forgotten. With no other machine online, it stays and is
// retried there rather than waiting for a machine that is off.
func TestServiceAvoidedForAWhile(t *testing.T) {
	c, store := newServiceCore(t)
	for _, n := range []string{"nas", "pc"} {
		store.registerDevice(n, hashSecret(n))
	}
	store.setDeviceStatus("nas", true, []byte(`{"services":true,"always_on":true,"cpus":4}`))
	store.setDeviceStatus("pc", true, []byte(`{"services":true,"cpus":16}`))
	where := func() string {
		s, err := store.service("agenda")
		if err != nil {
			t.Fatal(err)
		}
		return s.Device
	}
	expire := func() {
		v, _ := c.failedOn.Load("agenda")
		a := v.(avoidance)
		a.until = time.Now().Add(-time.Second)
		c.failedOn.Store("agenda", a)
	}
	avoidedFor := func() time.Duration {
		v, _ := c.failedOn.Load("agenda")
		return time.Until(v.(avoidance).until).Round(time.Minute)
	}
	if err := c.registerServices(map[string]RunSpec{"agenda": {Image: "cal", Transport: "stdio"}}); err != nil {
		t.Fatal(err)
	}
	if where() != "nas" {
		t.Fatalf("agenda on %q, want nas", where())
	}

	// It fails on nas: pc takes it, nas is avoided for 5 minutes.
	c.moveFailed("agenda", "nas", serviceMoveAfter)
	if where() != "pc" || c.avoided("agenda") != "nas" || avoidedFor() != 5*time.Minute {
		t.Fatalf("after failing on nas: on %q, avoided %q for %s", where(), c.avoided("agenda"), avoidedFor())
	}
	c.placeServices()
	if where() != "pc" {
		t.Fatalf("agenda on %q while nas is avoided, want pc", where())
	}
	// The while is over: nas, the better machine, takes it back.
	expire()
	c.placeServices()
	c.placeServices()
	if where() != "nas" || c.avoided("agenda") != "" {
		t.Fatalf("after the while: on %q, avoided %q", where(), c.avoided("agenda"))
	}
	// It fails there again: avoided longer.
	c.moveFailed("agenda", "nas", serviceMoveAfter)
	if where() != "pc" || avoidedFor() != 15*time.Minute {
		t.Fatalf("failing again: on %q, avoided for %s", where(), avoidedFor())
	}
	// Back on nas, it runs: its failures there are forgotten.
	expire()
	c.placeServices()
	c.placeServices()
	c.serviceRuns("agenda", "nas")
	if _, ok := c.failedOn.Load("agenda"); ok {
		t.Fatal("the failures on nas are kept once it runs there")
	}

	// pc is off: a tool failing on nas stays there, retried by its device.
	store.setDeviceStatus("pc", false, []byte(`{"services":true,"cpus":16}`))
	c.moveFailed("agenda", "nas", serviceMoveAfter)
	if where() != "nas" || c.avoided("agenda") != "" {
		t.Fatalf("with nas alone online: on %q, avoided %q", where(), c.avoided("agenda"))
	}
}

// An avoided device is a penalty, not a ban: it is left out while another
// online device can take the tool, and is the one left when none can.
func TestServiceDevicesAvoided(t *testing.T) {
	nas := DeviceRow{Name: "nas", Online: true, Info: json.RawMessage(`{"services":true,"always_on":true}`)}
	pc := DeviceRow{Name: "pc", Online: true, Info: json.RawMessage(`{"services":true}`)}
	mac := DeviceRow{Name: "mac", Online: false, Info: json.RawMessage(`{"services":true}`)}
	p := placement{Service: true}
	names := func(devices []DeviceRow) (out []string) {
		for _, n := range devices {
			out = append(out, n.Name)
		}
		return out
	}
	for _, c := range []struct {
		devices []DeviceRow
		avoid   string
		want    []string
	}{
		{[]DeviceRow{nas, pc, mac}, "", []string{"nas"}},
		{[]DeviceRow{nas, pc, mac}, "nas", []string{"pc", "mac"}},
		{[]DeviceRow{nas, mac}, "nas", []string{"nas"}}, // the only one online
		{[]DeviceRow{nas}, "nas", []string{"nas"}},
	} {
		if got := names(serviceDevices(c.devices, p, c.avoid)); !slices.Equal(got, c.want) {
			t.Errorf("devices %v avoiding %q: %v, want %v", names(c.devices), c.avoid, got, c.want)
		}
	}
	if elsewhere([]DeviceRow{nas, mac}, p, "nas") || !elsewhere([]DeviceRow{nas, pc}, p, "nas") {
		t.Error("elsewhere")
	}
}
