package server

import (
	"context"
	"net"
	"testing"
)

func TestDatabaseEndpointAvailabilityRecordsResolvedServiceEndpoint(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	got, reason := databaseEndpointAvailability(context.Background(), doSQLDatabaseCandidate{
		Host: "127.0.0.1",
		Port: port,
	})
	if got != "endpoint_available" || reason != "service_endpoint_connection_succeeded" {
		t.Fatalf("availability = %q, reason = %q", got, reason)
	}
}

func TestDatabaseEndpointAvailabilityRecordsMissingServiceEndpoint(t *testing.T) {
	got, reason := databaseEndpointAvailability(context.Background(), doSQLDatabaseCandidate{Host: "caas-mysql.caas-system.svc"})
	if got != "endpoint_unavailable" || reason != "service_endpoint_or_port_unresolved" {
		t.Fatalf("availability = %q, reason = %q", got, reason)
	}
}

func TestDatabaseEndpointAvailabilityRecordsConnectionFailure(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	got, reason := databaseEndpointAvailability(context.Background(), doSQLDatabaseCandidate{
		Host: "127.0.0.1",
		Port: port,
	})
	if got != "endpoint_unavailable" || reason != "service_endpoint_connection_failed" {
		t.Fatalf("availability = %q, reason = %q", got, reason)
	}
}
