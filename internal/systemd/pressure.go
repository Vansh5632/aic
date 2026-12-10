package systemd

import (
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// PressureSample is the highest some-avg10 reading, in millionths of 100 percent.
// 1000000 is 100 percent. OK is false when the host pressure files cannot be read.
type PressureSample struct {
	CPU, Memory, IO int64
	OK              bool
}

// ReadPressure reads /proc/pressure and the platform slice pressure files.
// A missing slice file is ignored. A missing host file makes OK false.
func ReadPressure(procRoot, cgroupRoot string) (PressureSample, error) {
	sample := PressureSample{OK: true}
	for _, kind := range []string{"cpu", "memory", "io"} {
		text, err := os.ReadFile(filepath.Join(procRoot, kind))
		if err != nil {
			return PressureSample{}, err
		}
		value, err := ParseSomeAvg10(string(text))
		if err != nil {
			return PressureSample{}, err
		}
		setPressure(&sample, kind, value)
	}
	for _, slice := range []string{PlatformSlice, ControlSlice, WorkloadSlice} {
		base := cgroupRoot
		if slice != PlatformSlice {
			base = filepath.Join(cgroupRoot, PlatformSlice)
		}
		for _, kind := range []string{"cpu", "memory", "io"} {
			path := filepath.Join(base, slice, kind+".pressure")
			text, err := os.ReadFile(path)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return PressureSample{}, err
			}
			value, err := ParseSomeAvg10(string(text))
			if err != nil {
				return PressureSample{}, err
			}
			setPressure(&sample, kind, value)
		}
	}
	return sample, nil
}

func setPressure(sample *PressureSample, kind string, value int64) {
	switch kind {
	case "cpu":
		if value > sample.CPU {
			sample.CPU = value
		}
	case "memory":
		if value > sample.Memory {
			sample.Memory = value
		}
	case "io":
		if value > sample.IO {
			sample.IO = value
		}
	}
}

// ParseSomeAvg10 returns the some avg10 field as millionths of 100 percent.
func ParseSomeAvg10(text string) (int64, error) {
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 0 || fields[0] != "some" {
			continue
		}
		for _, field := range fields[1:] {
			if !strings.HasPrefix(field, "avg10=") {
				continue
			}
			raw, err := strconv.ParseFloat(strings.TrimPrefix(field, "avg10="), 64)
			if err != nil {
				return 0, err
			}
			return int64(math.Round(raw * 10000)), nil
		}
	}
	return 0, os.ErrNotExist
}
