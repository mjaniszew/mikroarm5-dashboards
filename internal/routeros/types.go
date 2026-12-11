// Package routeros is a minimal read-only client for the RouterOS v7 REST API.
package routeros

import (
	"context"
	"errors"
	"time"
)

// ErrUnauthorized is returned when the router rejects the credentials.
var ErrUnauthorized = errors.New("routeros: unauthorized")

// Resource holds /system/resource data.
type Resource struct {
	CPULoad  int
	CPUCount int
	FreeMem  uint64
	TotalMem uint64
	FreeHDD  uint64
	TotalHDD uint64
	Uptime   time.Duration
	Version  string
	Board    string
	Arch     string
}

// Health holds /system/health data.
type Health struct {
	TemperatureC *float64 // nil when the device has no temperature sensor
}

// Interface holds /interface data.
type Interface struct {
	Name     string
	Type     string
	Running  bool
	Disabled bool
	RxBytes  uint64
	TxBytes  uint64
}

// Physical reports whether the interface is a physical port.
func (i Interface) Physical() bool {
	switch i.Type {
	case "ether", "wlan", "wifi", "lte":
		return true
	}
	return false
}

// Client reads data from a router.
type Client interface {
	Resource(ctx context.Context) (Resource, error)
	Health(ctx context.Context) (Health, error)
	Interfaces(ctx context.Context) ([]Interface, error)
	Identity(ctx context.Context) (string, error)
}
