// Package ride holds the Temporal contract of docs/contracts/temporal.md:
// workflow and activity names, Update names and IDs, states, inputs and
// outputs. The workflow/activity structs deliberately have NO JSON tags: the
// Temporal data converter uses Go field names on both sides, and adding tags
// on only one side would silently break Updates.
package ride
