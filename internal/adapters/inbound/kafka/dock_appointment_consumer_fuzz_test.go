package kafka

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/claudioed/inbound-receiving/internal/application/usecases"
)

// Never-failing appliers: with them every outcome of HandleMessage is a deterministic one (not a
// CloudEvent, unknown type, malformed data) and the consumer contract is that those are logged and
// returned as nil. A non-nil error would retry a poison message forever; a panic kills the process.
type (
	okBooked         struct{}
	okCancelled      struct{}
	okRescheduled    struct{}
	okDoorReassigned struct{}
)

func (okBooked) Handle(context.Context, string, usecases.DockAppointmentBooked) (usecases.Outcome, error) {
	return "", nil
}

func (okCancelled) Handle(context.Context, string, string, int64) (usecases.Outcome, error) {
	return "", nil
}

func (okRescheduled) Handle(context.Context, string, usecases.DockAppointmentRescheduled) (usecases.Outcome, error) {
	return "", nil
}

func (okDoorReassigned) Handle(context.Context, string, usecases.DockAppointmentDoorReassigned) (usecases.Outcome, error) {
	return "", nil
}

var dockEventTypes = []string{
	TypeDockAppointmentBooked, TypeDockAppointmentCancelled, TypeDockAppointmentRescheduled,
	TypeDockAppointmentDoorReassigned, "com.warehouse.wms.somebody.else.Unrelated",
}

func dockConsumerForFuzz() *DockAppointmentConsumer {
	return &DockAppointmentConsumer{
		Booked: okBooked{}, Cancelled: okCancelled{}, Rescheduled: okRescheduled{}, DoorReassigned: okDoorReassigned{},
		Logger: quiet(),
	}
}

// FuzzDockAppointmentConsumerEventData: a well-formed CloudEvent envelope around ANY data payload never
// panics the consumer and never makes it return an error.
func FuzzDockAppointmentConsumerEventData(f *testing.F) {
	f.Add(uint8(0), "ev-1", []byte(`{"appointment_id":"a1","version":1}`))
	f.Add(uint8(1), "ev-2", []byte(`{"appointment_id":"","version":-1}`))
	f.Add(uint8(2), "ev-3", []byte(`{"version":"x"}`))
	f.Add(uint8(3), "ev-4", []byte(`null`))
	c := dockConsumerForFuzz()
	f.Fuzz(func(t *testing.T, typeIdx uint8, id string, data []byte) {
		env := map[string]any{
			"specversion": "1.0", "id": id, "source": "/fuzz", "type": dockEventTypes[int(typeIdx)%len(dockEventTypes)],
			"time": "2026-10-08T14:00:00Z", "datacontenttype": "application/json",
		}
		if json.Valid(data) {
			env["data"] = json.RawMessage(data)
		} else {
			env["data"] = string(data)
		}
		raw, err := json.Marshal(env)
		if err != nil {
			t.Skip()
		}
		if err := c.HandleMessage(context.Background(), raw); err != nil {
			t.Fatalf("HandleMessage returned %v for a never-failing applier (data %q)", err, data)
		}
	})
}

// FuzzDockAppointmentConsumerRawMessage: any bytes on the topic never panic the consumer and never make
// it return an error (a non-CloudEvent is logged and skipped).
func FuzzDockAppointmentConsumerRawMessage(f *testing.F) {
	f.Add([]byte(`{}`))
	f.Add([]byte(`not json`))
	f.Add([]byte{0x00, 0xff, '{'})
	c := dockConsumerForFuzz()
	f.Fuzz(func(t *testing.T, raw []byte) {
		if err := c.HandleMessage(context.Background(), raw); err != nil {
			t.Fatalf("HandleMessage returned %v for raw %q", err, raw)
		}
	})
}
