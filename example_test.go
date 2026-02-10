package runtime_test

import (
	"fmt"
	"time"

	"github.com/runcfg/gostat/runtime"
)

func ExampleInit() {
	// Initialize gostat runtime collector
	runtime.Init(runtime.Config{
		OutputFile:    "gostat-runtime.json",
		SampleRate:    1.0,
		TrackTime:     true,
		TrackMemory:   true,
		FlushInterval: 5 * time.Second,
	})
	defer runtime.Shutdown()
}

func ExampleTrack() {
	runtime.Init(runtime.DefaultConfig())
	defer runtime.Shutdown()

	// Track a named function
	processData := func(data []byte) {
		defer runtime.Track("processData")()

		// Simulate work
		time.Sleep(10 * time.Millisecond)
	}

	processData([]byte("test"))
}

func ExampleTrackFunc() {
	runtime.Init(runtime.DefaultConfig())
	defer runtime.Shutdown()

	// TrackFunc automatically derives the function name
	myFunction := func() {
		defer runtime.TrackFunc()()

		// Simulate work
		time.Sleep(5 * time.Millisecond)
	}

	myFunction()
}

func ExampleGetStats() {
	runtime.Init(runtime.DefaultConfig())
	defer runtime.Shutdown()

	// Do some tracked work
	for i := 0; i < 100; i++ {
		func() {
			defer runtime.Track("workFunction")()
			time.Sleep(time.Millisecond)
		}()
	}

	// Get current statistics
	stats := runtime.GetStats()
	for name, s := range stats {
		fmt.Printf("%s: calls=%d, avg=%v\n", name, s.CallCount, s.AvgTime)
	}
}
