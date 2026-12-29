package dag

import "fmt"

// runEntriesPresent refuses a saved run whose task or attempt list holds a
// null entry: every reader dereferences them. The saved body is otherwise
// used as decoded; it is not re-compared with the envelope or re-encoded.
func runEntriesPresent(run *runDoc) error {
	if run == nil {
		return fmt.Errorf("the DAG run is unavailable")
	}
	for _, task := range run.Tasks {
		if task == nil {
			return fmt.Errorf("the DAG task is unavailable")
		}
		for _, attempt := range task.Attempts {
			if attempt == nil {
				return fmt.Errorf("the DAG attempt is unavailable")
			}
		}
	}
	return nil
}
