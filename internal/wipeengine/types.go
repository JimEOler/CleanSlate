// Package wipeengine implements raw unbuffered sector-aligned HDD overwrite
// with full read-back verification and Windows device-native SSD/NVMe sanitize.
package wipeengine

import (
	"errors"
	"io"
	"time"

	"cleanslate/internal/discovery"
)

const (
	// DefaultChunkSize is the default 1 MiB transfer unit for unbuffered I/O.
	DefaultChunkSize = 1 << 20

	// DefaultProgressInterval is the default throttle interval between live progress updates.
	DefaultProgressInterval = 250 * time.Millisecond

	// DefaultSanitizeTimeoutSeconds is passed to Windows IOCTL_STORAGE_REINITIALIZE_MEDIA for NVMe.
	DefaultSanitizeTimeoutSeconds uint32 = 3600

	throughputWindow = 10 * time.Second
)

// ErrDeviceDisconnected indicates the target drive was disconnected or disappeared
// during I/O or device control execution.
var ErrDeviceDisconnected = errors.New("device disconnected")

// WipeMethod selects the erasure method executed by wipeengine.
type WipeMethod string

const (
	MethodFast           WipeMethod = "fast"
	MethodLevel1         WipeMethod = "level1"
	MethodLevel2         WipeMethod = "level2"
	MethodNativeSanitize WipeMethod = "native_sanitize"
)

// WipeOutcome describes the strict terminal outcome of a wipe or sanitize run.
type WipeOutcome string

const (
	OutcomeCompleted    WipeOutcome = "completed"
	OutcomeFailed       WipeOutcome = "failed"
	OutcomeInconclusive WipeOutcome = "inconclusive"
)

// PassStatus captures per-pass execution, verification, and mismatch statistics.
type PassStatus struct {
	Index         int
	Name          string
	Pattern       string
	State         string
	BytesWritten  uint64
	BytesVerified uint64
	Mismatches    uint64
	Duration      time.Duration
}

// WipeProgress carries throttled live telemetry for UI and event reporting.
type WipeProgress struct {
	Method         WipeMethod
	CurrentPass    int
	TotalPasses    int
	OverallPercent float64
	PassPercent    float64
	Passes         []PassStatus
	Elapsed        time.Duration
	Remaining      time.Duration
	ThroughputBps  float64
	CurrentOffset  uint64
	TotalBytes     uint64
	CancelAllowed  bool
	StatusText     string
}

// WipeResult captures the authoritative terminal state and verification boundary of a wipe run.
type WipeResult struct {
	Method             WipeMethod
	Outcome            WipeOutcome
	Headline           string
	Summary            string
	StartedAt          time.Time
	EndedAt            time.Time
	Passes             []PassStatus
	SanitizeDetail     string
	Mismatches         uint64
	FailedOffset       *uint64
	FailedLBA          *uint64
	FailedChunk        *uint64
	LastVerifiedOffset uint64
	ProgressPercent    float64
	ErrMessage         string
	VerificationScope  string
}

// RawDisk provides raw sector-aligned disk I/O, explicit flushing, and hardware
// media reinitialization over a verified target handle.
type RawDisk interface {
	SizeBytes() uint64
	LogicalSectorBytes() uint32
	WriteAt(p []byte, off int64) (int, error)
	ReadAt(p []byte, off int64) (int, error)
	Flush() error
	ReinitializeMedia(method discovery.SanitizeMethod, timeoutSec uint32, disallowUnrestrictedExit bool) error
	Close() error
}

// BufferAllocator supplies aligned scratch buffers and deterministic release functions.
type BufferAllocator interface {
	Alloc(size int) (buf []byte, release func(), err error)
}

// OverwriteOptions configures chunking, aligned buffer allocation, CSPRNG source,
// clock injection, and progress emission cadence for RunOverwrite.
type OverwriteOptions struct {
	ChunkSize        int
	Allocator        BufferAllocator
	RandReader       io.Reader
	Now              func() time.Time
	ProgressInterval time.Duration
}
