// Package sysmem reports the machine's physical memory. The overload guard and
// the runtime soft memory limit both need it, and both must keep working (by
// reporting 0 = unknown) on platforms where it cannot be read.
package sysmem

// Total returns the machine's physical memory in bytes, or 0 when it cannot be
// determined.
func Total() uint64 {
	return total()
}

// PercentOf returns used as a percentage of total. A zero total (unknown)
// reports 0 so callers can treat the value as "no signal".
func PercentOf(used, total uint64) int {
	if total == 0 {
		return 0
	}
	return int(used * 100 / total)
}
