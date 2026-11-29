package main

import (
	"errors"
	"os"
	"runtime"
	"runtime/pprof"
	"runtime/trace"
)

func profile(path, kind string) (func() error, error) {
	noOp := func() error { return nil }
	if path == "" && kind == "" {
		return noOp, nil
	}
	switch kind {
	case "cpu", "trace", "heap", "goroutine", "block", "mutex":
	default:
		return noOp, errors.New("invalid profile kind")
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return noOp, err
	}
	switch kind {
	case "cpu":
		if err = pprof.StartCPUProfile(file); err == nil {
			return func() error { pprof.StopCPUProfile(); return file.Close() }, nil
		}
	case "trace":
		if err = trace.Start(file); err == nil {
			return func() error { trace.Stop(); return file.Close() }, nil
		}
	default:
		oldMutex := 0
		if kind == "block" {
			runtime.SetBlockProfileRate(1)
		}
		if kind == "mutex" {
			oldMutex = runtime.SetMutexProfileFraction(1)
		}
		return func() error {
			if kind == "block" {
				runtime.SetBlockProfileRate(0)
			}
			if kind == "mutex" {
				runtime.SetMutexProfileFraction(oldMutex)
			}
			return errors.Join(pprof.Lookup(kind).WriteTo(file, 0), file.Close())
		}, nil
	}
	file.Close()
	return noOp, err
}
