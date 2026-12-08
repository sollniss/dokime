package toxiproxy

import (
	"strconv"
	"strings"
	"time"
)

// EventKind is the name of a control operation in the history of a proxy.
type EventKind string

const (
	EventAdd     EventKind = "add"
	EventRemove  EventKind = "remove"
	EventDown    EventKind = "down"
	EventRestore EventKind = "restore"
	EventClose   EventKind = "close"
)

// Event is 1 control change that the package tried. The history also records
// the changes that failed. The history does not record the traffic.
type Event struct {
	// Kind is the operation of the event.
	Kind EventKind
	// Time is the time of the change, from the clock of the process.
	Time time.Time
	// Fault is the name of the fault, for [EventAdd] and [EventRemove].
	Fault string
	// Toxics holds the toxics of an [EventAdd] event. Do not change them.
	Toxics []Toxic
	// Outages is the number of open outages after an [EventDown] or
	// [EventRestore] event.
	Outages int
	// Err is the error of the operation, or nil. If a change fails, the
	// cleanup retries it, so a later event of the same kind usually follows.
	Err error
}

// String renders the event for logs and for failure output.
func (e Event) String() string {
	var b strings.Builder
	b.WriteString(string(e.Kind))
	switch e.Kind {
	case EventAdd:
		b.WriteByte(' ')
		b.WriteString(e.Fault)
		for _, toxic := range e.Toxics {
			b.WriteString(" [")
			b.WriteString(toxic.String())
			b.WriteByte(']')
		}
	case EventRemove:
		b.WriteByte(' ')
		b.WriteString(e.Fault)
	case EventDown, EventRestore:
		b.WriteString(" (active outages: ")
		b.WriteString(strconv.Itoa(e.Outages))
		b.WriteByte(')')
	case EventClose:
	}
	if e.Err != nil {
		b.WriteString(": ")
		b.WriteString(e.Err.Error())
	}
	return b.String()
}
