package stream

import (
	"bytes"
	"testing"
)

func TestBrokerTenantIsolationBeforeDeduplicationAndDelivery(t *testing.T) {
	b := NewBroker()
	subs := make(map[string]*Subscription)
	for _, tenant := range []string{"tenant-a", "tenant-b", ""} {
		sub := NewSubscription()
		sub.ID = tenant
		sub.Tenant = tenant
		sub.TargetFormat = "json"
		b.AddSubscription(sub)
		t.Cleanup(func() { b.RemoveSubscription(sub) })
		subs[tenant] = sub
	}
	for _, tenant := range []string{"tenant-b", "", "tenant-a"} {
		// Identical IDs in independent scopes must not poison deduplication.
		b.PublishEvent(Event{Tenant: tenant, ID: "same-id", Type: "event", SourceFormat: "json", Payload: []byte(`{"id":"` + tenant + `"}`)})
		for scope, sub := range subs {
			if scope == tenant {
				select {
				case frame := <-sub.Queue:
					if !bytes.Contains(frame.Payload, []byte(`"id":"`+tenant+`"`)) {
						t.Fatalf("tenant %q got incorrect frame: %s", scope, frame.Payload)
					}
				default:
					t.Fatalf("tenant %q did not get its own event", scope)
				}
			} else {
				select {
				case frame := <-sub.Queue:
					t.Fatalf("tenant %q got another tenant's event: %s", scope, frame.Payload)
				default:
				}
			}
		}
	}
	b.Publish("json", "event", []byte(`{"legacy":true}`))
	if len(subs[""].Queue) != 1 || len(subs["tenant-a"].Queue) != 0 || len(subs["tenant-b"].Queue) != 0 {
		t.Fatal("legacy Publish must deliver only to the empty tenant scope")
	}
}
