// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package model

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPromptText(t *testing.T) {
	task := &Task{
		Agent: &AgentSpec{Prompt: "${TEXT} ${COUNT} ${ENV} ${OPEN}"},
		Parameters: []TaskParam{
			{Kind: ParamEnv, Key: "COUNT", Type: "number"},
			{Kind: ParamEnv, Key: "ENV", Choices: []string{"prod", "dev"}},
			{Kind: ParamEnv, Key: "UNUSED"},
			{Kind: ParamArg, Key: "TEXT"},
			{Kind: ParamEnv, Key: "TEXT"},
			{Kind: ParamEnv, Key: "OPEN", Choices: []string{"a"}, AllowCustom: true},
		},
	}
	v := new("x")
	assert.Empty(t, task.PromptText(map[string]*string{"COUNT": v, "ENV": v, "UNUSED": v, "TEXT": nil}))
	assert.Equal(t, "TEXT", task.PromptText(map[string]*string{"TEXT": v}))
	assert.Equal(t, "OPEN", task.PromptText(map[string]*string{"OPEN": v}))
	task.Agent = nil
	assert.Empty(t, task.PromptText(map[string]*string{"TEXT": v}))
}
