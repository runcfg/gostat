// 'runtime' package provides instrumentation for Go programs.
// for analysis by the GoStat CLI tool.
package runtime

import (
	"encoding/json"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

type Config struct {
	// default: "gostat-runtime.json"
	OutputFile string

	// what fraction of calls to track (0.0-1.0, default: 1.0)
	SampleRate float64

	// execution time tracking (default: true)
	TrackTime bool

	// memory allocation tracking (default: true)
	TrackMemory bool

	// cadence for flusing data to disk (default: 5s)
	FlushInterval time.Duration

	// max number of entries to buffer before forcing a flush
	BufferSize int
}

func DefaultConfig() Config {
	return Config{
		OutputFile:    "gostat-runtime.json",
		SampleRate:    1.0,
		TrackTime:     true,
		TrackMemory:   true,
		FlushInterval: 5 * time.Second,
		BufferSize:    10000,
	}
}

type FunctionCall struct {
	Function   string        `json:"function"`
	Package    string        `json:"package"`
	File       string        `json:"file"`
	Line       int           `json:"line"`
	Duration   time.Duration `json:"duration_ns"`
	MemAlloc   int64         `json:"mem_alloc_bytes,omitempty"`
	CallCount  int64         `json:"call_count"`
	TotalTime  time.Duration `json:"total_time_ns"`
	Caller     string        `json:"caller,omitempty"`
	CallerLine int           `json:"caller_line,omitempty"`
	Timestamp  time.Time     `json:"timestamp"`
}

type RuntimeData struct {
	Version     string                    `json:"version"`
	Timestamp   time.Time                 `json:"timestamp"`
	Duration    time.Duration             `json:"collection_duration_ns"`
	Config      Config                    `json:"config"`
	Functions   map[string]*FunctionStats `json:"functions"`
	CallGraph   []CallEdge                `json:"call_graph"`
	HotPaths    []HotPath                 `json:"hot_paths"`
	MemoryStats MemoryStats               `json:"memory_stats"`
}

type FunctionStats struct {
	Name      string        `json:"name"`
	Package   string        `json:"package"`
	File      string        `json:"file"`
	Line      int           `json:"line"`
	CallCount int64         `json:"call_count"`
	TotalTime time.Duration `json:"total_time_ns"`
	MinTime   time.Duration `json:"min_time_ns"`
	MaxTime   time.Duration `json:"max_time_ns"`
	AvgTime   time.Duration `json:"avg_time_ns"`
	MemAlloc  int64         `json:"mem_alloc_bytes"`
}

type CallEdge struct {
	Caller    string `json:"caller"`
	Callee    string `json:"callee"`
	CallCount int64  `json:"call_count"`
}

type HotPath struct {
	Path      []string `json:"path"`
	CallCount int64    `json:"call_count"`
	TotalTime int64    `json:"total_time_ns"`
}

type MemoryStats struct {
	TotalAlloc   uint64 `json:"total_alloc_bytes"`
	HeapAlloc    uint64 `json:"heap_alloc_bytes"`
	HeapObjects  uint64 `json:"heap_objects"`
	NumGC        uint32 `json:"num_gc"`
	PauseTotalNs uint64 `json:"pause_total_ns"`
}

var (
	collector     *Collector
	collectorOnce sync.Once
	initialized   atomic.Bool
)

type Collector struct {
	config    Config
	startTime time.Time

	mu        sync.RWMutex
	functions map[string]*FunctionStats
	callGraph map[string]map[string]int64 // caller -> callee -> count

	flushTicker *time.Ticker
	done        chan struct{}
	wg          sync.WaitGroup
}

// Init initializes the runtime collector with the given configuration.
// Call this at the start of your main function.
func Init(cfg Config) {
	collectorOnce.Do(func() {
		if cfg.OutputFile == "" {
			cfg.OutputFile = "gostat-runtime.json"
		}
		if cfg.SampleRate <= 0 {
			cfg.SampleRate = 1.0
		}
		if cfg.FlushInterval <= 0 {
			cfg.FlushInterval = 5 * time.Second
		}
		if cfg.BufferSize <= 0 {
			cfg.BufferSize = 10000
		}

		collector = &Collector{
			config:    cfg,
			startTime: time.Now(),
			functions: make(map[string]*FunctionStats),
			callGraph: make(map[string]map[string]int64),
			done:      make(chan struct{}),
		}

		// Start background flusher
		collector.flushTicker = time.NewTicker(cfg.FlushInterval)
		collector.wg.Add(1)
		go collector.backgroundFlush()

		initialized.Store(true)
	})
}

// Track records a function call. Use with defer e.g.:
//
//	func MyFunction() {
//	    defer runtime.Track("MyFunction")()
//	    // ... function body
//	}
func Track(name string) func() {
	if !initialized.Load() || collector == nil {
		return func() {}
	}

	start := time.Now()
	var memStart uint64
	if collector.config.TrackMemory {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		memStart = m.TotalAlloc
	}

	// Get caller info
	pc, file, line, _ := runtime.Caller(1)
	callerFn := runtime.FuncForPC(pc)
	callerName := ""
	if callerFn != nil {
		callerName = callerFn.Name()
	}

	return func() {
		duration := time.Since(start)

		var memAlloc int64
		if collector.config.TrackMemory {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			memAlloc = int64(m.TotalAlloc - memStart)
		}

		collector.record(name, file, line, duration, memAlloc, callerName)
	}
}

// Like func Track but automatically derives the function name.
// Use with defer e.g.:
//
//	func MyFunction() {
//	    defer runtime.TrackFunc()()
//	    // ... function body
//	}
func TrackFunc() func() {
	if !initialized.Load() || collector == nil {
		return func() {}
	}

	pc, file, line, ok := runtime.Caller(1)
	if !ok {
		return func() {}
	}

	fn := runtime.FuncForPC(pc)
	if fn == nil {
		return func() {}
	}

	name := fn.Name()
	start := time.Now()

	var memStart uint64
	if collector.config.TrackMemory {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		memStart = m.TotalAlloc
	}

	// Get caller info
	callerPC, _, _, _ := runtime.Caller(2)
	callerFn := runtime.FuncForPC(callerPC)
	callerName := ""
	if callerFn != nil {
		callerName = callerFn.Name()
	}

	return func() {
		duration := time.Since(start)

		var memAlloc int64
		if collector.config.TrackMemory {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			memAlloc = int64(m.TotalAlloc - memStart)
		}

		collector.record(name, file, line, duration, memAlloc, callerName)
	}
}

func (c *Collector) record(name, file string, line int, duration time.Duration, memAlloc int64, caller string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	stats, exists := c.functions[name]
	if !exists {
		stats = &FunctionStats{
			Name:    name,
			File:    file,
			Line:    line,
			MinTime: duration,
			MaxTime: duration,
		}
		c.functions[name] = stats
	}

	stats.CallCount++
	stats.TotalTime += duration
	stats.MemAlloc += memAlloc

	if duration < stats.MinTime {
		stats.MinTime = duration
	}
	if duration > stats.MaxTime {
		stats.MaxTime = duration
	}
	stats.AvgTime = time.Duration(int64(stats.TotalTime) / stats.CallCount)

	// Track call graph
	if caller != "" {
		if c.callGraph[caller] == nil {
			c.callGraph[caller] = make(map[string]int64)
		}
		c.callGraph[caller][name]++
	}
}

func (c *Collector) backgroundFlush() {
	defer c.wg.Done()

	for {
		select {
		case <-c.flushTicker.C:
			c.flush()
		case <-c.done:
			return
		}
	}
}

func (c *Collector) flush() error {
	c.mu.RLock()
	data := c.buildRuntimeData()
	c.mu.RUnlock()

	jsonData, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}

	return os.WriteFile(c.config.OutputFile, jsonData, 0644)
}

func (c *Collector) buildRuntimeData() RuntimeData {
	var edges []CallEdge
	for caller, callees := range c.callGraph {
		for callee, count := range callees {
			edges = append(edges, CallEdge{
				Caller:    caller,
				Callee:    callee,
				CallCount: count,
			})
		}
	}

	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	return RuntimeData{
		Version:   "1.0",
		Timestamp: time.Now(),
		Duration:  time.Since(c.startTime),
		Config:    c.config,
		Functions: c.functions,
		CallGraph: edges,
		HotPaths:  []HotPath{}, // TODO: compute hot paths
		MemoryStats: MemoryStats{
			TotalAlloc:   m.TotalAlloc,
			HeapAlloc:    m.HeapAlloc,
			HeapObjects:  m.HeapObjects,
			NumGC:        m.NumGC,
			PauseTotalNs: m.PauseTotalNs,
		},
	}
}

// Writes final data to disk before closing app
// Call this with defer in main (ideally)
func Shutdown() {
	if !initialized.Load() || collector == nil {
		return
	}

	collector.flushTicker.Stop()
	close(collector.done)
	collector.wg.Wait()

	// Final flush
	collector.flush()

	initialized.Store(false)
}

func GetStats() map[string]*FunctionStats {
	if !initialized.Load() || collector == nil {
		return nil
	}

	collector.mu.RLock()
	defer collector.mu.RUnlock()

	// Return a copy
	result := make(map[string]*FunctionStats)
	for k, v := range collector.functions {
		statsCopy := *v
		result[k] = &statsCopy
	}
	return result
}

// Immediately writes current data to disk (uhhh, be careful calling this too often...).
func ForceFlush() error {
	if !initialized.Load() || collector == nil {
		return nil
	}
	return collector.flush()
}
