package agentcore

import "testing"

func TestNestedToolBudgetReservationIsAtomic(t *testing.T) {
	budget := newToolExecutionBudget(1)
	if !budget.reserve() {
		t.Fatal("first reservation failed")
	}
	if budget.reserve() {
		t.Fatal("second reservation exceeded the hard cap")
	}
	budget.release()
	if !budget.reserve() {
		t.Fatal("released reservation was not reusable")
	}
}
