package driver

// RunTagKey tags EC2 instances that something other than the suite or tofu creates for a run (Rancher's
// node driver), with the run ID as value, so the run's destroy.sh can find and terminate them.
const RunTagKey = "dtf-run"

// TaggedInstancesMarker, in a run's state directory, tells destroy.sh the run created RunTagKey instances.
const TaggedInstancesMarker = "tagged-instances"
