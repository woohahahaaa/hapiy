//go:build !linux && !darwin && !windows

package sysmem

// Physical memory is not readable on this platform; callers treat 0 as "no
// signal" and skip percentage-based decisions.
func total() uint64 {
	return 0
}
