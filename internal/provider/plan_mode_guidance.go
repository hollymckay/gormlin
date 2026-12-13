package provider

// planModeDAGGuidance rides the plan tier's per-turn instruction. Plan mode is
// where a big task gets its shape, and a plan written as one long serial list
// runs one step at a time even when most of its parts do not depend on each
// other. A contributor asked for a plan mode that "actually understands how to
// create large complex dags and why that should be the goal up front for
// bigger tasks" without being told each time; small serial work stays serial.
const planModeDAGGuidance = "When the work has parts that do not depend on each other, plan it as a Jobs DAG " +
	"(dag spec_submit) rather than a serial list: name the small independent leaves that can run in parallel, " +
	"what each one depends on, the integration step that joins them, and how the result is checked; " +
	"make the plan's steps follow those waves. Keep simple serial work serial."
