package main

import (
	"go.temporal.io/sdk/workflow"

	"ridematching/internal/contracts/ride"
	"ridematching/internal/ride/activities"
	rideworkflow "ridematching/internal/ride/workflow"
)

// registrar is the subset of the Temporal worker used at registration time.
type registrar interface {
	RegisterWorkflowWithOptions(w interface{}, options workflow.RegisterOptions)
	RegisterActivity(a interface{})
}

// register wires the workflow and all 15 activities under the contract names.
// Every exported method of *activities.Activities is an activity, so helpers
// in B05/B06 are deliberately unexported.
func register(r registrar, acts *activities.Activities) {
	r.RegisterWorkflowWithOptions(rideworkflow.RideWorkflow, workflow.RegisterOptions{
		Name: ride.WorkflowType,
	})
	r.RegisterActivity(acts)
}
