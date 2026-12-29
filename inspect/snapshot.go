package inspect

import "strings"

// metadataSize measures captured text without serializing or allocating application-sized buffers.
func metadataSize(o Observation) int {
	return len(o.ID) + len(o.Category) + len(o.Source) + len(o.Title) + len(o.Status) + len(o.Phase) + len(o.Error) + len(o.ActivityID) + len(o.ParentID) + len(o.RootID) + len(o.MessageID)
}

// detachObservation copies small strings as well as containers. A substring can
// otherwise retain an arbitrarily large backing allocation despite a small byte charge.
func detachObservation(o Observation) Observation {
	o.ID = strings.Clone(o.ID)
	o.Category = strings.Clone(o.Category)
	o.Source = strings.Clone(o.Source)
	o.Title = strings.Clone(o.Title)
	o.Status = strings.Clone(o.Status)
	o.Phase = strings.Clone(o.Phase)
	o.Error = strings.Clone(o.Error)
	o.ActivityID = strings.Clone(o.ActivityID)
	o.ParentID = strings.Clone(o.ParentID)
	o.RootID = strings.Clone(o.RootID)
	o.MessageID = strings.Clone(o.MessageID)
	data := make(map[string]string, len(o.Data))
	for k, v := range o.Data {
		data[strings.Clone(k)] = strings.Clone(v)
	}
	o.Data = data
	return o
}
