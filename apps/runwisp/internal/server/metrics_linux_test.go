// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package server

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMemPressureReadsSomeAvg10(t *testing.T) {
	high := memPressure("some avg10=12.50 avg60=3.00 avg300=1.00 total=123\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n")
	require.NotNil(t, high)
	assert.True(t, *high)

	low := memPressure("some avg10=0.18 avg60=0.11 avg300=0.16 total=427862339\nfull avg10=0.18 avg60=0.10 avg300=0.15 total=391574875\n")
	require.NotNil(t, low)
	assert.False(t, *low)

	assert.Nil(t, memPressure(""))
	assert.Nil(t, memPressure("full avg10=50.00\n"))
}
