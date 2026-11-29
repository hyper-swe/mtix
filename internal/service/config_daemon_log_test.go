// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/service"
)

// MTIX-259.2: the daemon's own log is bounded by two registry keys with
// liberal defaults.
func TestConfig_DaemonLogKeys_DefaultsAreTheLiberalBetaValues(t *testing.T) {
	cs, err := service.NewConfigService("")
	require.NoError(t, err)

	size, err := cs.Get("daemon.log.max_size")
	require.NoError(t, err)
	assert.Equal(t, "10MiB", size)
	keep, err := cs.Get("daemon.log.keep")
	require.NoError(t, err)
	assert.Equal(t, "5", keep)

	assert.Equal(t, service.DefaultDaemonLogMaxSize, cs.DaemonLogMaxSize())
	assert.Equal(t, int64(10*1024*1024), cs.DaemonLogMaxSize())
	assert.Equal(t, service.DefaultDaemonLogKeep, cs.DaemonLogKeep())
	assert.Equal(t, 5, cs.DaemonLogKeep())
}

func TestParseDaemonLogMaxSize_Table(t *testing.T) {
	tests := []struct {
		in      string
		want    int64
		wantErr bool
	}{
		{"10485760", 10485760, false},
		{"10MiB", 10 << 20, false},
		{"64KiB", 64 << 10, false},
		{"65536", 65536, false},
		{"1GiB", 1 << 30, false},
		{" 2MiB ", 2 << 20, false},
		{"65535", 0, true},
		{"63KiB", 0, true},
		{"1025MiB", 0, true},
		{"1073741825", 0, true},
		{"0", 0, true},
		{"-5MiB", 0, true},
		{"", 0, true},
		{"ten", 0, true},
		{"10MB", 0, true},
		{"1.5MiB", 0, true},
		{"9223372036854775807GiB", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := service.ParseDaemonLogMaxSize(tt.in)
			if tt.wantErr {
				require.ErrorIs(t, err, model.ErrInvalidInput)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestParseDaemonLogKeep_Table(t *testing.T) {
	tests := []struct {
		in      string
		want    int
		wantErr bool
	}{
		{"1", 1, false},
		{"5", 5, false},
		{"100", 100, false},
		{" 7 ", 7, false},
		{"0", 0, true},
		{"101", 0, true},
		{"-1", 0, true},
		{"", 0, true},
		{"many", 0, true},
		{"2.5", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := service.ParseDaemonLogKeep(tt.in)
			if tt.wantErr {
				require.ErrorIs(t, err, model.ErrInvalidInput)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestConfig_SetDaemonLogKeys_ValidatesBeforeStoring(t *testing.T) {
	cs, err := service.NewConfigService(filepath.Join(t.TempDir(), "config.yaml"))
	require.NoError(t, err)

	_, err = cs.Set("daemon.log.max_size", "1KiB")
	require.ErrorIs(t, err, model.ErrInvalidInput)
	_, err = cs.Set("daemon.log.keep", "0")
	require.ErrorIs(t, err, model.ErrInvalidInput)
	assert.Equal(t, service.DefaultDaemonLogMaxSize, cs.DaemonLogMaxSize(), "a refused value must not be stored")
	assert.Equal(t, service.DefaultDaemonLogKeep, cs.DaemonLogKeep())

	_, err = cs.Set("daemon.log.max_size", "2MiB")
	require.NoError(t, err)
	_, err = cs.Set("daemon.log.keep", "3")
	require.NoError(t, err)
	assert.Equal(t, int64(2<<20), cs.DaemonLogMaxSize())
	assert.Equal(t, 3, cs.DaemonLogKeep())

	got, err := cs.Get("daemon.log.max_size")
	require.NoError(t, err)
	assert.Equal(t, "2MiB", got)
}

func TestConfig_DaemonLogKeys_AreListedAsValidKeys(t *testing.T) {
	keys := service.ValidConfigKeys()
	assert.Contains(t, keys, "daemon.log.max_size")
	assert.Contains(t, keys, "daemon.log.keep")
}
