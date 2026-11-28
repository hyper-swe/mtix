// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

// frac returns done/total, so a case reads like the ratio it names.
func frac(done, total float64) float64 { return done / total }

// progressFloorCases is the shared table for every CLI percent surface
// (MTIX-296, FR-5.7): a percent never rounds partial work up, and only a
// complete value (p >= 1) reads 100%. Out-of-range and non-finite values clamp.
var progressFloorCases = []struct {
	name string
	p    float64
	want string
}{
	{"zero_of_one", 0.0 / 1.0, "0%"},
	{"one_of_one", frac(1, 1), "100%"},
	{"199_of_200", 199.0 / 200.0, "99%"},
	{"200_of_201", 200.0 / 201.0, "99%"},
	{"999_of_1000", 999.0 / 1000.0, "99%"},
	{"one_third", 1.0 / 3.0, "33%"},
	{"two_thirds_floors_not_rounds", 2.0 / 3.0, "66%"},
	{"fraction_point_29_exact_decimal", 0.29, "29%"},
	{"half", 0.5, "50%"},
	{"below_one_ulp", math.Nextafter(1.0, 0.0), "99%"},
	{"nan", math.NaN(), "0%"},
	{"negative", -1.0, "0%"},
	{"negative_inf", math.Inf(-1), "0%"},
	{"above_one", 2.5, "100%"},
	{"positive_inf", math.Inf(1), "100%"},
}

// TestProgressPercent_Table_FloorsAndOnlyCompleteReads100 pins the helper.
func TestProgressPercent_Table_FloorsAndOnlyCompleteReads100(t *testing.T) {
	for _, tt := range progressFloorCases {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ProgressPercent(tt.p))
		})
	}
}

// wantFilledCells is the independent expectation for the filled cell count:
// 0 for NaN, negatives and zero; the full width for p >= 1 (including +Inf);
// floor(p*width) otherwise (MTIX-296, FR-5.7).
func wantFilledCells(p float64, width int) int {
	switch {
	case math.IsNaN(p) || p <= 0:
		return 0
	case p >= 1:
		return width
	default:
		return int(math.Floor(p * float64(width)))
	}
}

// TestProgressBar_Table_PercentFloorsAndBarStaysInRange renders the bar for
// every case: the percent text floors, the cells total the width, and the
// filled cell count matches the clamped value, so fill and label agree.
func TestProgressBar_Table_PercentFloorsAndBarStaysInRange(t *testing.T) {
	const width = 10
	for _, tt := range progressFloorCases {
		t.Run(tt.name, func(t *testing.T) {
			bar := ProgressBar(tt.p, width)
			assert.Contains(t, bar, "] "+tt.want)
			filled := strings.Count(bar, "█")
			empty := strings.Count(bar, "░")
			assert.Equal(t, width, filled+empty, "bar cells stay at width")
			assert.Equal(t, wantFilledCells(tt.p, width), filled, "filled cells")
		})
	}
}

// TestFormatNodeRow_Table_ProgressCellFloors checks the list and tree table cell.
func TestFormatNodeRow_Table_ProgressCellFloors(t *testing.T) {
	for _, tt := range progressFloorCases {
		t.Run(tt.name, func(t *testing.T) {
			row := FormatNodeRow("PROJ-1", "in_progress", 2, "t", tt.p, false)
			assert.Equal(t, tt.want, row[3])
		})
	}
}

// TestTreeLine_Table_ProgressBarFloors checks the ASCII tree line.
func TestTreeLine_Table_ProgressBarFloors(t *testing.T) {
	for _, tt := range progressFloorCases {
		if tt.p <= 0 || math.IsNaN(tt.p) {
			continue // TreeLine omits the bar for no progress.
		}
		t.Run(tt.name, func(t *testing.T) {
			line := TreeLine("PROJ-1", "in_progress", "t", tt.p, "", true, 0, false)
			assert.Contains(t, line, "] "+tt.want+" ")
		})
	}
}

// TestRenderListNodes_PartialProgress_ShowsFlooredPercent drives the
// mtix list table (show.go) with 200/201 and 2/3.
func TestRenderListNodes_PartialProgress_ShowsFlooredPercent(t *testing.T) {
	saveAndResetApp(t)
	nodes := []*model.Node{
		{ID: "PROJ-1", Title: "a", Status: model.StatusOpen, Progress: 200.0 / 201.0},
		{ID: "PROJ-2", Title: "b", Status: model.StatusOpen, Progress: 2.0 / 3.0},
		{ID: "PROJ-3", Title: "c", Status: model.StatusDone, Progress: 1.0},
	}
	out := captureStdout(t, func() { require.NoError(t, renderListNodes(nodes, len(nodes), nil)) })
	assert.Contains(t, out, "99%")
	assert.Contains(t, out, "66%")
	assert.Contains(t, out, "100%")
	assert.NotContains(t, out, "67%")
}

// TestPrintNodeList_PartialProgress_ShowsFlooredPercent drives the query
// result table (query.go) with 999/1000 and 1/3.
func TestPrintNodeList_PartialProgress_ShowsFlooredPercent(t *testing.T) {
	saveAndResetApp(t)
	nodes := []*model.Node{
		{ID: "PROJ-1", Title: "a", Status: model.StatusOpen, Progress: 999.0 / 1000.0},
		{ID: "PROJ-2", Title: "b", Status: model.StatusOpen, Progress: 2.0 / 3.0},
	}
	out := captureStdout(t, func() { require.NoError(t, printNodeList(nodes, len(nodes), nil)) })
	assert.Contains(t, out, "99%")
	assert.Contains(t, out, "66%")
	assert.NotContains(t, out, "67%")
	assert.NotContains(t, out, "100%")
}
