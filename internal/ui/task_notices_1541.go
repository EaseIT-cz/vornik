package ui

// taskNotice is what an action on a task tells the person who took it.
type taskNotice struct {
	Text string
	Bad  bool // nothing was done
}

// taskNotices are the words for the codes that the task page's actions put in
// ?notice=. The page printed the code itself, "budget-clamped-no-increase",
// and any other text that a link carried (GitHub #1541). An unknown code shows
// nothing.
var taskNotices = map[string]taskNotice{
	"answer-sent":        {Text: "Your answer is stored. The task goes on."},
	"message-sent":       {Text: "Your message is stored. The task reads it when it runs next."},
	"message-requeued":   {Text: "Your message is stored, and the task runs again with it."},
	"directive-recorded": {Text: "Your instruction is stored. The task reads it when it runs next."},
	"directive-requeued": {Text: "Your instruction is stored, and the task runs again with it."},
	"brief-amended":      {Text: "The task's brief is changed."},
	"budget-raised":      {Text: "The task's budget is raised, and the task goes on."},
	"paused":             {Text: "The task is paused."},
	"resumed":            {Text: "The task goes on."},
	"approved":           {Text: "Approved. The task goes on."},
	"rejected":           {Text: "Rejected. The task does not run."},
	"task-closed":        {Text: "The task is closed."},
	"task-cancelled":     {Text: "The task is cancelled."},
	"task-aborted":       {Text: "The task is stopped. Nothing runs again."},
	"task-retried":       {Text: "The task is in the queue again."},
	"post-mortem-ready":  {Text: "The explanation of this failure is below."},

	"post-mortem-failed":         {Text: "The explanation could not be written. The daemon's log says why.", Bad: true},
	"empty-message":              {Text: "Not sent: write a message first.", Bad: true},
	"empty-answer":               {Text: "Not sent: choose or write an answer first.", Bad: true},
	"empty-amend":                {Text: "Not changed: write the new brief first.", Bad: true},
	"message-failed":             {Text: "Your message could not be stored. Send it again.", Bad: true},
	"answer-failed":              {Text: "Your answer could not be used. Reload the page to see what the task waits for.", Bad: true},
	"amend-failed":               {Text: "The new brief could not be stored. Send it again.", Bad: true},
	"missing-checkpoint":         {Text: "Not sent: the page did not say which question you answered. Reload it and answer again.", Bad: true},
	"checkpoint-stale":           {Text: "Not used: the task no longer waits for this answer.", Bad: true},
	"checkpoint-resolved":        {Text: "Not used: this question was answered already, or the task asks something else now.", Bad: true},
	"taint-admin-required":       {Text: "Not done: only an administrator may let this out.", Bad: true},
	"budget-admin-required":      {Text: "Not done: only an administrator may raise a task's budget.", Bad: true},
	"budget-value-required":      {Text: "Not done: write the new budget in dollars, more than 0.", Bad: true},
	"budget-not-raised":          {Text: "Not done: the new budget has to be higher than the current one.", Bad: true},
	"budget-clamped-no-increase": {Text: "Not done: the project allows no higher budget for one task.", Bad: true},
	"task-terminal":              {Text: "Not changed: the task has ended.", Bad: true},
	"task-not-cancellable":       {Text: "Not cancelled: the task has ended already.", Bad: true},
	"task-not-retriable":         {Text: "Not run again: only a task that failed, was cancelled or is completed can run again.", Bad: true},
	"paused-stale":               {Text: "Not paused: the task's state changed meanwhile.", Bad: true},
	"paused-elsewhere":           {Text: "Not paused: the task runs on another node of the cluster, and this console cannot stop it. Pause it on a worker, for example with vornikctl task pause.", Bad: true},
	"resumed-elsewhere":          {Text: "Not resumed: only a worker of the cluster can go on with this task. Resume it there, for example with vornikctl task resume.", Bad: true},
	"pause-failed":               {Text: "The task could not be paused and may still run. Try again.", Bad: true},
	"paused-failed":              {Text: "The task could not be paused and may still run. Try again.", Bad: true},
	"resumed-stale":              {Text: "Not resumed: the task is no longer paused.", Bad: true},
	"resumed-failed":             {Text: "The task could not be resumed. Try again.", Bad: true},
	"approved-stale":             {Text: "Not approved: the task no longer waits for approval.", Bad: true},
	"approved-failed":            {Text: "The approval could not be stored. Try again.", Bad: true},
	"rejected-stale":             {Text: "Not rejected: the task no longer waits for approval.", Bad: true},
	"rejected-failed":            {Text: "The rejection could not be stored. Try again.", Bad: true},
	"close-not-eligible":         {Text: "Not closed: only a task that has ended or waits for somebody can be closed.", Bad: true},
	"close-stale":                {Text: "Not closed: the task's state changed meanwhile.", Bad: true},
	"close-failed":               {Text: "The task could not be closed. Try again.", Bad: true},
}
