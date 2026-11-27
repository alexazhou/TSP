package api

import (
	"fmt"
	"gTSP/src/pal"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
)

const (
	// DefaultHeadBytes is the fixed size of the true head lens: the first
	// 4 KB of a stream are mirrored in a dedicated slice and never lost to
	// ring eviction.
	DefaultHeadBytes = 4 * 1024

	// DefaultProcRingBytes caps per-stream memory in ProcBuffer so a chatty
	// surviving descendant cannot grow gtsp memory without bound.
	DefaultProcRingBytes = 512 * 1024

	// DefaultMaxProcBufferBytes is the historical name of DefaultProcRingBytes,
	// kept so existing call sites keep compiling with identical semantics.
	DefaultMaxProcBufferBytes = DefaultProcRingBytes

	// writeLockChunkBytes is the lock granularity for one Write call: a huge
	// pipe chunk is applied in 64 KB slices so pollers are never starved by a
	// single multi-megabyte critical section.
	writeLockChunkBytes = 64 * 1024

	// DefaultProcessReaperInterval is how often the registry reaper scans for
	// completed process entries that no longer have surviving descendants.
	DefaultProcessReaperInterval = 5 * time.Minute

	// DefaultCompletedProcessTTL is how long a completed process entry with no
	// surviving descendants is retained in the registry before removal.
	// Adjust as needed; entries with active descendants are never auto-killed
	// or removed by the reaper.
	DefaultCompletedProcessTTL = 30 * time.Minute
)

// ProcBuffer is a thread-safe bounded byte buffer used for process
// stdout/stderr capture. It is a pure byte container with **zero UTF-8
// logic**: alignment is a rendering concern (Layer 4), not a storage one.
//
// Three parts (see gtsp/doc/design/process-output-buffer-redesign.md §3.3):
//
//   - head: a write-through mirror of the one-dimensional array [0, headMax).
//     Once lineStart reaches headMax, cursor = max(lineStart, Start()) >=
//     headMax, so nothing can touch [0, headMax) again and head freezes for
//     good. That is what keeps the true stream head readable even after the
//     tail ring has evicted it.
//   - ring: Layer 1 sliding window holding the trailing DefaultProcRingBytes.
//   - writer: Layer 2 \r/\n cursor state machine deciding where bytes land and
//     what counts as committed.
type ProcBuffer struct {
	// MaxBytes overrides DefaultProcRingBytes (used by tests to force wrapping).
	MaxBytes int
	// HeadMaxBytes overrides DefaultHeadBytes (used by tests to force head freeze).
	HeadMaxBytes int

	mu     sync.Mutex
	head   []byte // write-through mirror of [0, headMaxBytes()); cap <= headMax
	ring   RingBuffer
	writer CRLineWriter
	closed bool
}

// BufferStats is the zero-copy status view used by `include_output: false` and
// by tool cursor bookkeeping.
type BufferStats struct {
	CommittedBytes int64 `json:"committed_bytes"` // bytes finalized by \n (or EOF Flush)
	TotalBytes     int64 `json:"total_bytes"`     // logical total, including the pending tail
	StartOffset    int64 `json:"start_offset"`    // oldest logical offset still retained
	PendingBytes   int64 `json:"pending_bytes"`   // tail not yet finalized = Total - Committed
	Overflow       bool  `json:"overflow"`        // StartOffset > 0
}

// ReadSliceResult is the result of a bounded sequential window read.
//
// Data is always a pure byte range: no rune alignment, no trimming. Data only
// covers finalized bytes ([Start(), Committed())) so that a page never ends
// with a half line that would be re-emitted after the next \n.
type ReadSliceResult struct {
	Data           []byte
	NextBaseOffset int64 // logical offset of Data[0]; echoes the request when there is no data
	CommittedBytes int64 // current readable upper bound
	TotalBytes     int64 // current logical total
	EvictedBytes   int64 // bytes lost when OffsetExpired (StartOffset - requestedOffset)
	PendingBytes   int64 // tail not yet finalized = TotalBytes - CommittedBytes
	Overflow       bool
	OffsetExpired  bool // requestedOffset < StartOffset
}

// HeadTailSnapshot is the result of a head+tail window read.
type HeadTailSnapshot struct {
	Full        []byte // set when the whole retained range fit the request
	Head        []byte // set when split: true stream head [0, len(Head)), <= headMax
	Tail        []byte // set when split: true stream tail
	Split       bool
	TotalBytes  int64
	StartOffset int64
	Overflow    bool
}

// TailSnapshot is the result of a tail-only window read.
type TailSnapshot struct {
	Data        []byte
	BeforeBytes int64 // logical bytes preceding Data[0] (= TotalBytes - len(Data))
	TotalBytes  int64
	Overflow    bool
}

func (b *ProcBuffer) maxBytes() int {
	if b.MaxBytes > 0 {
		return b.MaxBytes
	}
	return DefaultProcRingBytes
}

func (b *ProcBuffer) headMaxBytes() int {
	if b.HeadMaxBytes > 0 {
		return b.HeadMaxBytes
	}
	return DefaultHeadBytes
}

// procSink is the lock-free ByteArraySink view of a ProcBuffer. The caller
// (ProcBuffer itself) must already hold b.mu: that is what makes "write head
// then write ring" a single atomic step for readers.
type procSink struct{ b *ProcBuffer }

// WriteAt writes p at logical offset, mirroring the part that falls inside
// [0, headMax) into b.head and forwarding everything to the tail ring.
func (s procSink) WriteAt(offset int64, p []byte) {
	b := s.b
	if len(p) == 0 {
		return
	}

	// 1) Drop the prefix that already slid out of the ring window.
	if start := b.ring.Start(); offset < start {
		skip := start - offset
		if skip > int64(len(p)) {
			skip = int64(len(p))
		}
		offset += skip
		p = p[skip:]
		if len(p) == 0 {
			return
		}
	}

	// 2) Write-through the head lens. head never shrinks, so [0, len(head))
	// is always a faithful copy of the stream prefix; the fill is contiguous
	// because a byte in [0, headMax) is only written after the cursor walked
	// past it (or after an explicit \r back to lineStart, which is itself
	// already fully materialized).
	if headMax := b.headMaxBytes(); offset < int64(headMax) {
		n := len(p)
		if rem := headMax - int(offset); n > rem {
			n = rem
		}
		end := int(offset) + n
		if cap(b.head) < headMax {
			grown := make([]byte, len(b.head), headMax)
			copy(grown, b.head)
			b.head = grown
		}
		if len(b.head) < end {
			b.head = b.head[:end]
		}
		copy(b.head[int(offset):end], p[:n])
	}

	// 3) Forward to the tail ring (overwrite first, append second — Layer 1).
	b.ring.WriteAt(offset, p)
}

// Start returns the oldest retained logical offset.
func (s procSink) Start() int64 { return s.b.ring.Start() }

// Len returns the current logical total (pending tail included).
func (s procSink) Len() int64 { return s.b.ring.Len() }

// Write never short-writes and never errors: the pipe drain goroutine must keep
// making progress even when the buffer is full or a single write exceeds the
// whole capacity. Large chunks are applied in writeLockChunkBytes slices, each
// in its own critical section.
func (b *ProcBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for off := 0; off < len(p); {
		end := off + writeLockChunkBytes
		if end > len(p) {
			end = len(p)
		}
		b.mu.Lock()
		if want := b.maxBytes(); b.ring.MaxBytes() != want {
			b.ring.SetMaxBytes(want)
		}
		b.writer.Write(p[off:end], procSink{b})
		b.mu.Unlock()
		off = end
	}
	return len(p), nil
}

// Flush finalizes the pending (not yet newline-terminated) tail. It must be
// called when the pipe reaches EOF, otherwise a stream that never ends with a
// newline would keep its last line invisible to offset-mode readers.
func (b *ProcBuffer) Flush() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.writer.Flush(procSink{b})
}

// ReadHeadTail copies the leading headMaxBytes and the trailing tailMaxBytes of
// the retained range. It performs no line scanning: policy lives in tools.
//
// headMaxBytes <= 0 means "use the buffer's own head cap"; the head is never
// larger than what ProcBuffer actually mirrored.
func (b *ProcBuffer) ReadHeadTail(headMaxBytes, tailMaxBytes int) HeadTailSnapshot {
	b.mu.Lock()
	defer b.mu.Unlock()

	headCap := b.headMaxBytes()
	if headMaxBytes > 0 && headMaxBytes < headCap {
		headCap = headMaxBytes
	}
	if tailMaxBytes < 0 {
		tailMaxBytes = 0
	}

	total := b.ring.Len()
	start := b.ring.Start()
	res := HeadTailSnapshot{TotalBytes: total, StartOffset: start, Overflow: start > 0}

	if !res.Overflow && total <= int64(headCap+tailMaxBytes) {
		res.Full = b.ring.Slice(0, total)
		return res
	}

	res.Split = true
	hn := len(b.head)
	if hn > headCap {
		hn = headCap
	}
	if hn > 0 {
		res.Head = append([]byte(nil), b.head[:hn]...)
	}
	res.Tail = b.ring.Slice(total-int64(tailMaxBytes), total)
	return res
}

// ReadTail copies the trailing tailMaxBytes of the retained range.
func (b *ProcBuffer) ReadTail(tailMaxBytes int) TailSnapshot {
	b.mu.Lock()
	defer b.mu.Unlock()

	total := b.ring.Len()
	start := b.ring.Start()
	res := TailSnapshot{TotalBytes: total, Overflow: start > 0}
	if tailMaxBytes <= 0 || total == 0 {
		res.BeforeBytes = total
		return res
	}

	from := total - int64(tailMaxBytes)
	if from < start {
		from = start
	}
	res.Data = b.ring.Slice(from, total)
	res.BeforeBytes = total - int64(len(res.Data))
	return res
}

// ReadFrom copies at most maxReadBytes bytes starting at offset, restricted to
// the finalized range [Start(), Committed()).
//
//   - offset < 0: treated as 0.
//   - offset >= Committed: Data == nil, NextBaseOffset == offset (a cursor never
//     moves backwards). A stream still inside its first unterminated line is
//     therefore invisible here by design; use ReadTail or PendingBytes.
//   - offset < StartOffset: OffsetExpired, EvictedBytes reports the gap, read
//     resumes at StartOffset.
func (b *ProcBuffer) ReadFrom(offset int64, maxReadBytes int) ReadSliceResult {
	b.mu.Lock()
	defer b.mu.Unlock()

	sink := procSink{b}
	start := b.ring.Start()
	total := b.ring.Len()
	committed := b.writer.Committed(sink)

	res := ReadSliceResult{
		TotalBytes:     total,
		CommittedBytes: committed,
		PendingBytes:   total - committed,
		Overflow:       start > 0,
	}
	if offset < 0 {
		offset = 0
	}
	if offset >= committed {
		res.NextBaseOffset = offset
		return res
	}
	if offset < start {
		res.OffsetExpired = true
		res.EvictedBytes = start - offset
		offset = start
	}
	res.NextBaseOffset = offset

	if maxReadBytes <= 0 {
		return res
	}
	to := offset + int64(maxReadBytes)
	if to > committed {
		to = committed
	}
	if to <= offset {
		return res
	}
	res.Data = b.ring.Slice(offset, to)
	return res
}

// Stats returns the status view without copying any output bytes.
func (b *ProcBuffer) Stats() BufferStats {
	b.mu.Lock()
	defer b.mu.Unlock()

	sink := procSink{b}
	total := b.ring.Len()
	committed := b.writer.Committed(sink)
	start := b.ring.Start()
	return BufferStats{
		CommittedBytes: committed,
		TotalBytes:     total,
		StartOffset:    start,
		PendingBytes:   total - committed,
		Overflow:       start > 0,
	}
}

// Close releases buffer resources. It is idempotent and a no-op in Phase 1;
// Phase 2 will delete the backing temp file here.
func (b *ProcBuffer) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
}

// String materializes the whole retained range.
//
// TEST/DEBUG ONLY: production polling must use ReadFrom/ReadHeadTail/ReadTail/
// Stats so a single call never copies the full 512 KB.
func (b *ProcBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ring.String()
}

// Truncated reports whether any earlier bytes were evicted from the tail ring.
func (b *ProcBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ring.Start() > 0
}

// BackgroundProcess tracks a running or completed background process.
type BackgroundProcess struct {
	ID        string
	Command   string
	SessionID string
	StartedAt time.Time
	cmd       *exec.Cmd
	tree      *pal.ProcessTreeHandle
	Stdout    *ProcBuffer
	Stderr    *ProcBuffer
	mu        sync.Mutex
	done      bool
	doneAt    time.Time
	exitCode  int
	waitChan  chan struct{}
	ioDone    chan struct{}
}

// IsDone returns true if the main shell process has exited.
func (bp *BackgroundProcess) IsDone() bool {
	bp.mu.Lock()
	defer bp.mu.Unlock()
	return bp.done
}

// DoneAt returns the timestamp when the main shell process exited (zero if still running).
func (bp *BackgroundProcess) DoneAt() time.Time {
	bp.mu.Lock()
	defer bp.mu.Unlock()
	return bp.doneAt
}

// GetExitCode returns the process exit code (meaningful only when IsDone() == true).
func (bp *BackgroundProcess) GetExitCode() int {
	bp.mu.Lock()
	defer bp.mu.Unlock()
	return bp.exitCode
}

// WaitChan returns a channel that is closed when the main shell process exits.
func (bp *BackgroundProcess) WaitChan() <-chan struct{} {
	return bp.waitChan
}

// WaitIO waits for stdout/stderr copy goroutines to finish (pipe EOF) or until
// timeout elapses. Returns true if I/O completed before timeout.
func (bp *BackgroundProcess) WaitIO(timeout time.Duration) bool {
	if bp.ioDone == nil {
		return true
	}
	select {
	case <-bp.ioDone:
		return true
	default:
	}
	if timeout <= 0 {
		return false
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-bp.ioDone:
		return true
	case <-timer.C:
		return false
	}
}

// HasLeftoverProcesses returns true if any descendant process in the process
// group / Job Object is still alive.
func (bp *BackgroundProcess) HasLeftoverProcesses() bool {
	if bp.tree == nil {
		return false
	}
	return bp.tree.HasLeftoverProcesses()
}

// EnumerateLeftoverProcesses returns a snapshot of surviving descendant processes
// rooted at the exited shell command.
func (bp *BackgroundProcess) EnumerateLeftoverProcesses() *pal.LeftoverProcesses {
	if bp.tree == nil {
		return nil
	}
	return bp.tree.EnumerateLeftoverProcesses(bp.Command)
}

// Kill terminates the entire process tree (process group on Unix, Job Object on Windows).
func (bp *BackgroundProcess) Kill() {
	pal.KillProcessTree(bp.tree)
}

// Close releases platform-specific cleanup handles (e.g., Windows Job Object
// handle) and the output buffers. It is idempotent.
func (bp *BackgroundProcess) Close() {
	if bp.tree != nil {
		bp.tree.Close()
	}
	if bp.Stdout != nil {
		bp.Stdout.Close()
	}
	if bp.Stderr != nil {
		bp.Stderr.Close()
	}
}

// ProcessRegistry manages active and handed-over background processes.
type ProcessRegistry struct {
	mu     sync.Mutex
	procs  map[string]*BackgroundProcess
	nextID uint64
}

// NewProcessRegistry creates a new empty ProcessRegistry.
func NewProcessRegistry() *ProcessRegistry {
	return &ProcessRegistry{
		procs: make(map[string]*BackgroundProcess),
	}
}

// GlobalProcessRegistry is the singleton process registry.
var GlobalProcessRegistry = NewProcessRegistry()

func init() {
	GlobalProcessRegistry.StartReaper(DefaultProcessReaperInterval, DefaultCompletedProcessTTL)
}

// GenerateID returns a new unique process ID.
func (r *ProcessRegistry) GenerateID() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextID++
	return fmt.Sprintf("proc_%d", r.nextID)
}

// NewProcess wraps a started command in a BackgroundProcess, drains outR/errR into
// stdout/stderr in background goroutines, and begins waiting on cmd.Wait().
func (r *ProcessRegistry) NewProcess(
	id, command, sessionID string,
	cmd *exec.Cmd,
	tree *pal.ProcessTreeHandle,
	outR, errR *os.File,
	stdout, stderr *ProcBuffer,
) *BackgroundProcess {
	ioDone := make(chan struct{})
	bp := &BackgroundProcess{
		ID:        id,
		Command:   command,
		SessionID: sessionID,
		StartedAt: time.Now(),
		cmd:       cmd,
		tree:      tree,
		Stdout:    stdout,
		Stderr:    stderr,
		waitChan:  make(chan struct{}),
		ioDone:    ioDone,
	}

	var ioWG sync.WaitGroup
	if outR != nil {
		ioWG.Add(1)
		go func() {
			defer ioWG.Done()
			defer outR.Close()
			_, _ = io.Copy(stdout, outR)
			// Pipe EOF: the pending (not yet newline-terminated) tail is
			// finalized here so offset-mode readers can reach the last line.
			if stdout != nil {
				stdout.Flush()
			}
		}()
	}
	if errR != nil {
		ioWG.Add(1)
		go func() {
			defer ioWG.Done()
			defer errR.Close()
			_, _ = io.Copy(stderr, errR)
			if stderr != nil {
				stderr.Flush()
			}
		}()
	}
	go func() {
		ioWG.Wait()
		close(ioDone)
	}()

	go func() {
		err := cmd.Wait()
		bp.mu.Lock()
		bp.done = true
		bp.doneAt = time.Now()
		if err != nil {
			if exitErr, ok := err.(*exec.ExitError); ok {
				bp.exitCode = exitErr.ExitCode()
			}
		}
		bp.mu.Unlock()
		close(bp.waitChan)
	}()

	return bp
}

// Register adds a BackgroundProcess to the registry.
func (r *ProcessRegistry) Register(bp *BackgroundProcess) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.procs[bp.ID] = bp
}

// Get retrieves a BackgroundProcess by ID.
func (r *ProcessRegistry) Get(id string) (*BackgroundProcess, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	bp, ok := r.procs[id]
	return bp, ok
}

// KillAll terminates all registered background processes and releases their handles.
func (r *ProcessRegistry) KillAll() {
	r.mu.Lock()
	procs := make([]*BackgroundProcess, 0, len(r.procs))
	for _, bp := range r.procs {
		procs = append(procs, bp)
	}
	r.mu.Unlock()
	for _, bp := range procs {
		bp.Kill()
		bp.Close()
	}
}

// KillSession terminates all registered processes belonging to sessionID,
// releases their handles, and removes them from the registry.
func (r *ProcessRegistry) KillSession(sessionID string) {
	if sessionID == "" {
		return
	}
	r.mu.Lock()
	var procs []*BackgroundProcess
	for id, bp := range r.procs {
		if bp.SessionID == sessionID {
			procs = append(procs, bp)
			delete(r.procs, id)
		}
	}
	r.mu.Unlock()
	for _, bp := range procs {
		bp.Kill()
		bp.Close()
	}
}

// List returns all registered background processes.
func (r *ProcessRegistry) List() []*BackgroundProcess {
	r.mu.Lock()
	defer r.mu.Unlock()
	result := make([]*BackgroundProcess, 0, len(r.procs))
	for _, bp := range r.procs {
		result = append(result, bp)
	}
	return result
}

// ReapOnce removes completed entries whose main process exited more than ttl ago
// and that have no surviving descendant processes. Entries with active descendants
// or still-running main processes are never killed or removed.
func (r *ProcessRegistry) ReapOnce(ttl time.Duration) int {
	r.mu.Lock()
	candidates := make([]*BackgroundProcess, 0, len(r.procs))
	for _, bp := range r.procs {
		candidates = append(candidates, bp)
	}
	r.mu.Unlock()

	reaped := 0
	for _, bp := range candidates {
		if !bp.IsDone() {
			continue
		}
		doneAt := bp.DoneAt()
		if doneAt.IsZero() || time.Since(doneAt) <= ttl {
			continue
		}
		if bp.HasLeftoverProcesses() {
			continue
		}

		r.mu.Lock()
		if cur, ok := r.procs[bp.ID]; ok && cur == bp {
			delete(r.procs, bp.ID)
			reaped++
		}
		r.mu.Unlock()
		bp.Close()
	}
	return reaped
}

// StartReaper starts a background goroutine that periodically calls ReapOnce.
func (r *ProcessRegistry) StartReaper(interval, ttl time.Duration) {
	if interval <= 0 {
		return
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for range ticker.C {
			r.ReapOnce(ttl)
		}
	}()
}
