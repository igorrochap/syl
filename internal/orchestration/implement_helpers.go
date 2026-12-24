package orchestration

func incompleteImplementerTurn(execution implementExecution) (string, bool) {
	return incompleteWork(execution.Transcript)
}

func shouldContinueImplementerTurn(execution implementExecution, continuationTurns int) (string, bool) {
	if continuationTurns >= maxImplementContinuationTurns {
		return "", false
	}
	return incompleteImplementerTurn(execution)
}
