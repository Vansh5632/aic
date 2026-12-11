package network

import (
	"fmt"
	"net/netip"
)

// Interval is an inclusive IPv4 range.
type Interval struct {
	Start uint32
	End   uint32
}

// ParseCIDR returns the inclusive address interval of an IPv4 prefix.
func ParseCIDR(cidr string) (Interval, error) {
	prefix, err := netip.ParsePrefix(cidr)
	if err != nil {
		return Interval{}, fmt.Errorf("parse %q: %w", cidr, err)
	}
	prefix = prefix.Masked()
	if !prefix.Addr().Is4() {
		return Interval{}, fmt.Errorf("%s is not IPv4", cidr)
	}
	start, ok := addrUint(prefix.Addr())
	if !ok {
		return Interval{}, fmt.Errorf("%s is not IPv4", cidr)
	}
	size := uint32(1) << (32 - prefix.Bits())
	return Interval{Start: start, End: start + size - 1}, nil
}

// Conflicts drops the default route. 0.0.0.0/0 is not a pool conflict.
func Conflicts(items []Interval) []Interval {
	out := make([]Interval, 0, len(items))
	for _, item := range items {
		if item.Start == 0 && item.End == ^uint32(0) {
			continue
		}
		out = append(out, item)
	}
	return out
}

// Overlaps reports whether the closed intervals share an address.
func Overlaps(a, b Interval) bool {
	return a.Start <= b.End && b.Start <= a.End
}

// FirstFit selects the first aligned subnet of the requested prefix that
// does not overlap a used interval. The default route 0.0.0.0/0 is not a
// conflict and must not be passed in. Exhaustion returns an error.
func FirstFit(pool Interval, prefix int, used []Interval) (Interval, error) {
	if prefix < 1 || prefix > 30 {
		return Interval{}, fmt.Errorf("prefix %d leaves no network, gateway, and broadcast addresses", prefix)
	}
	poolBits := spanBits(pool)
	if prefix <= poolBits {
		return Interval{}, fmt.Errorf("prefix /%d is not longer than the pool", prefix)
	}
	size := uint32(1) << (32 - prefix)
	start := pool.Start
	if start%size != 0 {
		start += size - (start % size)
	}
	for start <= pool.End && pool.End-start+1 >= size {
		candidate := Interval{Start: start, End: start + size - 1}
		blocked := false
		for _, item := range used {
			if Overlaps(candidate, item) {
				blocked = true
				break
			}
		}
		if !blocked {
			return candidate, nil
		}
		if start > ^uint32(0)-size {
			break
		}
		start += size
	}
	return Interval{}, fmt.Errorf("address pool is exhausted")
}

func spanBits(pool Interval) int {
	span := uint64(pool.End) - uint64(pool.Start) + 1
	bits := 0
	for span > 1 {
		span >>= 1
		bits++
	}
	return 32 - bits
}

func addrUint(addr netip.Addr) (uint32, bool) {
	if !addr.Is4() {
		return 0, false
	}
	b := addr.As4()
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3]), true
}

// Gateway is the first host address of an IPv4 prefix, matching the address
// the broker asks Docker to use.
func Gateway(cidr string) (string, error) {
	prefix, err := netip.ParsePrefix(cidr)
	if err != nil {
		return "", err
	}
	prefix = prefix.Masked()
	if !prefix.Addr().Is4() || prefix.Bits() > 30 {
		return "", fmt.Errorf("%s has no gateway address", cidr)
	}
	return prefix.Addr().Next().String(), nil
}

// SpecialUse is the IANA IPv4 special-purpose set used as protected
// destinations. The default route is not included.
func SpecialUse() []string {
	return []string{
		"0.0.0.0/8",
		"10.0.0.0/8",
		"100.64.0.0/10",
		"127.0.0.0/8",
		"169.254.0.0/16",
		"172.16.0.0/12",
		"192.0.0.0/24",
		"192.0.2.0/24",
		"192.168.0.0/16",
		"198.18.0.0/15",
		"198.51.100.0/24",
		"203.0.113.0/24",
		"224.0.0.0/4",
		"240.0.0.0/4",
	}
}

// Capacity counts aligned blocks in the pool and how many of them do not
// overlap a used interval. The default route is not a used interval.
func Capacity(pool Interval, prefix int, used []Interval) (total, available int, err error) {
	if prefix < 1 || prefix > 30 {
		return 0, 0, fmt.Errorf("prefix %d leaves no network, gateway, and broadcast addresses", prefix)
	}
	size := uint32(1) << (32 - prefix)
	start := pool.Start
	if start%size != 0 {
		start += size - (start % size)
	}
	for start <= pool.End && pool.End-start+1 >= size {
		total++
		candidate := Interval{Start: start, End: start + size - 1}
		blocked := false
		for _, item := range Conflicts(used) {
			if Overlaps(candidate, item) {
				blocked = true
				break
			}
		}
		if !blocked {
			available++
		}
		if start > ^uint32(0)-size {
			break
		}
		start += size
	}
	if total == 0 {
		return 0, 0, fmt.Errorf("address pool is exhausted")
	}
	return total, available, nil
}

// Format returns the CIDR of an aligned interval.
func (iv Interval) Format() (string, error) {
	span := uint64(iv.End) - uint64(iv.Start) + 1
	if span == 0 || span&(span-1) != 0 || uint64(iv.Start)%span != 0 {
		return "", fmt.Errorf("interval is not an aligned prefix")
	}
	bits := 0
	for span > 1 {
		span >>= 1
		bits++
	}
	addr := netip.AddrFrom4([4]byte{byte(iv.Start >> 24), byte(iv.Start >> 16), byte(iv.Start >> 8), byte(iv.Start)})
	return netip.PrefixFrom(addr, 32-bits).String(), nil
}
