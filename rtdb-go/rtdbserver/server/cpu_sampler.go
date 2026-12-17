// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package server

import (
	"runtime"
	"sync"
	"time"
)

// processCPUSampler turns the cumulative process CPU counters returned by sampleProcessCPU into the
// status / Prometheus cpu shape: usage percent since the previous sample, the same value normalized
// by the host logical CPU count, and cumulative user/system milliseconds since the server started.
// Mirrors the Node engine's process.cpuUsage() sliding-window semantics.
type processCPUSampler struct {
	mu                   sync.Mutex
	baselineUserMicros   int64
	baselineSystemMicros int64
	prevUserMicros       int64
	prevSystemMicros     int64
	prevAtMs             int64
	available            bool
	percent              float64
	systemPercent        float64
	totalUserMs          float64
	totalSystemMs        float64
}

// newProcessCPUSampler captures the baseline at server creation time.
func newProcessCPUSampler() *processCPUSampler {
	sampler := &processCPUSampler{}
	user, system, ok := sampleProcessCPU()
	if ok {
		sampler.baselineUserMicros = user
		sampler.baselineSystemMicros = system
		sampler.prevUserMicros = user
		sampler.prevSystemMicros = system
		sampler.available = true
	}
	sampler.prevAtMs = time.Now().UnixMilli()
	return sampler
}

// snapshot returns the current cpu figures and advances the sampling window. When the platform
// sampler is unavailable the zero values are returned (never panics or fails the request).
func (p *processCPUSampler) snapshot() (percent float64, systemPercent float64, userMs float64, systemMs float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.available {
		return p.percent, p.systemPercent, p.totalUserMs, p.totalSystemMs
	}
	user, system, ok := sampleProcessCPU()
	if !ok {
		return p.percent, p.systemPercent, p.totalUserMs, p.totalSystemMs
	}
	nowMs := time.Now().UnixMilli()
	if user >= p.baselineUserMicros {
		p.totalUserMs = round2(float64(user-p.baselineUserMicros) / 1000)
	}
	if system >= p.baselineSystemMicros {
		p.totalSystemMs = round2(float64(system-p.baselineSystemMicros) / 1000)
	}
	if elapsedMs := nowMs - p.prevAtMs; elapsedMs > 0 {
		deltaMicros := (user - p.prevUserMicros) + (system - p.prevSystemMicros)
		usagePercent := float64(deltaMicros) / float64(elapsedMs) * 100
		if usagePercent < 0 {
			usagePercent = 0
		}
		p.percent = round2(usagePercent)
		hostCPUs := runtime.NumCPU()
		if hostCPUs < 1 {
			hostCPUs = 1
		}
		p.systemPercent = round2(usagePercent / float64(hostCPUs))
	}
	p.prevUserMicros = user
	p.prevSystemMicros = system
	p.prevAtMs = nowMs
	return p.percent, p.systemPercent, p.totalUserMs, p.totalSystemMs
}
