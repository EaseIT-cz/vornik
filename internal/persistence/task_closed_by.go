package persistence

// TaskClosedByGracePeriod is Task.ClosedBy when the system closed a COMPLETED
// task after its closure request stood unanswered. A person's close carries
// who closed it.
const TaskClosedByGracePeriod = "system_after_grace_period"
