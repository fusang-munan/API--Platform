package dataplane

import (
	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

// turnCorrelation applies the question boundary, then pins a websocket tool
// loop to the turn already open. A new question is not pinned, so the next
// reply can become its own row. activeTurn is uuid.Nil for ordinary HTTP.
func turnCorrelation(prompt string, correlation CallCorrelation, activeTurn uuid.UUID) (string, usage.CallCorrelation) {
	prompt, correlation = bindQuestionTurn(prompt, correlation)
	result := usage.CallCorrelation{
		TaskKey:            correlation.TaskKey,
		PreviousResponseID: correlation.PreviousResponseID,
		ClientTurnRef:      correlation.AgentTurnHeader,
		QuestionState:      correlation.QuestionState,
	}
	if result.QuestionState == usage.QuestionContinue && result.ClientTurnRef == "" {
		result.PinnedTurnID = activeTurn
	}
	return prompt, result
}
