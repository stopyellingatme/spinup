package billing

import (
	"reflect"
	"testing"
	"time"
	"unsafe"

	"github.com/riverqueue/river"

	"github.com/stopyellingatme/spinup/kit/jobs"
)

// periodicSchedule is one schedule that a test reads from a worker.
type periodicSchedule struct {
	every time.Duration
	args  river.JobArgs
}

// periodicSchedules reads the periodic jobs of w. The worker keeps them in
// unexported fields, and the kit has no reader for them. The test reads the
// fields with reflect, so a change of those fields fails the test loudly.
func periodicSchedules(t *testing.T, w *jobs.Worker) []periodicSchedule {
	t.Helper()
	field := func(v reflect.Value, name string) reflect.Value {
		f := v.FieldByName(name)
		if !f.IsValid() {
			t.Fatalf("the type %s has no field %s", v.Type(), name)
		}
		return reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem()
	}
	list := field(reflect.ValueOf(w).Elem(), "periodic")
	var out []periodicSchedule
	for i := 0; i < list.Len(); i++ {
		job := list.Index(i).Elem()
		schedule := field(job, "scheduleFunc").Interface().(river.PeriodicSchedule)
		construct := field(job, "constructorFunc").Interface().(river.PeriodicJobConstructor)
		args, _ := construct()
		now := time.Unix(1_700_000_000, 0)
		out = append(out, periodicSchedule{every: schedule.Next(now).Sub(now), args: args})
	}
	return out
}
