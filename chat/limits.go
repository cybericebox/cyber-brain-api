package chat

// Limit says which limit a controller refused a call for.
type Limit string

// The limits. A server may add more.
const (
	// LimitChats: the subject has as many chats as one may have, the sleeping ones too. One has to be closed.
	LimitChats Limit = "TOO_MANY_CHATS"
	// LimitAwake: as many chats of the subject are awake as may be at once. One has to be closed or to fall asleep.
	LimitAwake Limit = "TOO_MANY_AWAKE"
	// LimitDisk: there is no room for another chat of anybody.
	LimitDisk Limit = "DISK_FULL"
	// LimitRuns: the subject has as many runs as one may have.
	LimitRuns Limit = "TOO_MANY_RUNS"
	// LimitAllRuns: as many runs of everybody are going on as may be at once.
	LimitAllRuns Limit = "RUNS_FULL"
)
