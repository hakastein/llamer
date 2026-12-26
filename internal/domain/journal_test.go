package domain_test

import (
	"testing"

	"github.com/hakastein/llamer/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRestartDropsStageRecordsAndKeepsNumbers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	record := func(stage string, e domain.Event) {
		e.Header().Stage = stage
		require.NoError(t, domain.OpenJournal(dir, stage).Append(e))
	}
	record("logic", &domain.FindingEvent{Text: "прерванная попытка"})
	record("quality", &domain.FindingEvent{Text: "соседний этап"})
	record("logic", &domain.Command{Command: "assess"})
	record("skeptic", &domain.Verdict{ID: 2, Refuted: true})
	record("logic", &domain.Restart{})
	record("skeptic", &domain.Restart{})
	record("logic", &domain.FindingEvent{Text: "новая попытка"})

	state := domain.ReadRunState(dir)
	numbers := map[string]int{}
	for _, f := range state.Findings {
		numbers[f.Text] = f.ID
	}
	assert.Equal(t, map[string]int{"соседний этап": 2, "новая попытка": 3}, numbers)
	assert.False(t, state.FindingByID(2).Refuted)
	assert.Empty(t, state.Commands)
}

func TestOnlyKeepsNumbers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, stage := range []string{"logic", "quality"} {
		require.NoError(t, domain.OpenJournal(dir, stage).Append(&domain.FindingEvent{Meta: domain.Meta{Stage: stage}}))
	}
	state := domain.ReadRunState(dir).Only("quality")
	require.Len(t, state.Findings, 1)
	assert.Equal(t, "quality", state.Findings[0].Stage)
	assert.Equal(t, 2, state.Findings[0].ID)
	assert.Nil(t, state.FindingByID(1))
}
