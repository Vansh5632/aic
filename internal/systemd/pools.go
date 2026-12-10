package systemd

import "fmt"

// Limits is one slice ceiling. MemoryLow is omitted when it is zero.
// CPUWeight is the systemd CPUWeight property.
type Limits struct {
	CPUMillis   uint64
	MemoryBytes uint64
	SwapBytes   uint64
	Pids        uint64
	MemoryLow   uint64
	CPUWeight   uint64
}

// Pools is the daemon configuration ADR-0014 requires. None of the fields
// has a compiled default. The caller supplies every value.
type Pools struct {
	HeadroomMemory uint64
	Control        Limits
	Workload       Limits
	OvercommitNum  uint64
	OvercommitDen  uint64
}

// Validate rejects a pool set that cannot be applied. Workload swap must be
// zero until a recorded experiment approves a non-zero allowance.
func (p Pools) Validate() error {
	if err := positive("control", p.Control, true); err != nil {
		return err
	}
	if err := positive("workload", p.Workload, false); err != nil {
		return err
	}
	if p.Workload.SwapBytes != 0 {
		return fmt.Errorf("workload swap allowance must be 0")
	}
	if p.Workload.MemoryLow != 0 {
		return fmt.Errorf("workload memory.low is not supported")
	}
	if p.Control.MemoryLow > p.Control.MemoryBytes {
		return fmt.Errorf("control memory.low exceeds the control memory pool")
	}
	if p.OvercommitNum == 0 || p.OvercommitDen == 0 {
		return fmt.Errorf("cpu overcommit numerator and denominator are required")
	}
	return nil
}

// Fits reports whether the configured budgets fit the observed host.
func (p Pools) Fits(hostMemory, hostCPUMillis uint64) error {
	mem, err := add(p.HeadroomMemory, p.Control.MemoryBytes)
	if err != nil {
		return err
	}
	mem, err = add(mem, p.Workload.MemoryBytes)
	if err != nil {
		return err
	}
	if mem > hostMemory {
		return fmt.Errorf("headroom + control + workload memory %d exceeds host memory %d", mem, hostMemory)
	}
	cpu, err := add(p.Control.CPUMillis, p.Workload.CPUMillis)
	if err != nil {
		return err
	}
	if cpu > hostCPUMillis {
		return fmt.Errorf("control + workload cpu %d millis exceeds host cpu %d millis", cpu, hostCPUMillis)
	}
	return nil
}

// Platform is the ceiling of platform.slice: the sum of the control and workload pools.
func (p Pools) Platform() (Limits, error) {
	cpu, err := add(p.Control.CPUMillis, p.Workload.CPUMillis)
	if err != nil {
		return Limits{}, err
	}
	mem, err := add(p.Control.MemoryBytes, p.Workload.MemoryBytes)
	if err != nil {
		return Limits{}, err
	}
	swap, err := add(p.Control.SwapBytes, p.Workload.SwapBytes)
	if err != nil {
		return Limits{}, err
	}
	pids, err := add(p.Control.Pids, p.Workload.Pids)
	if err != nil {
		return Limits{}, err
	}
	weight := p.Workload.CPUWeight
	if p.Control.CPUWeight > weight {
		weight = p.Control.CPUWeight
	}
	return Limits{CPUMillis: cpu, MemoryBytes: mem, SwapBytes: swap, Pids: pids, CPUWeight: weight}, nil
}

func positive(name string, lim Limits, low bool) error {
	if lim.CPUMillis == 0 || lim.MemoryBytes == 0 || lim.Pids == 0 {
		return fmt.Errorf("%s cpu, memory, and pid pools are required", name)
	}
	if lim.CPUWeight < 1 || lim.CPUWeight > 10000 {
		return fmt.Errorf("%s cpu.weight must be from 1 to 10000", name)
	}
	if low && lim.MemoryLow == 0 {
		return fmt.Errorf("%s memory.low is required", name)
	}
	return nil
}

func add(a, b uint64) (uint64, error) {
	if a > ^uint64(0)-b {
		return 0, fmt.Errorf("pool sum overflows")
	}
	return a + b, nil
}
