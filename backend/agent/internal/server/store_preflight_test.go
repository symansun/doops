package server

import (
	"context"
	"strings"
	"testing"
)

func TestValidateGatewayMongoPreflightOptions(t *testing.T) {
	base := GatewayMongoPreflightOptions{
		URI:             "mongodb://user:synthetic@mongo.example/doops_gateway?tls=true",
		Database:        "doops_gateway",
		ConfirmDatabase: "doops_gateway",
	}
	if err := ValidateGatewayMongoPreflightOptions(base); err != nil {
		t.Fatalf("valid options rejected: %v", err)
	}
	for name, mutate := range map[string]func(*GatewayMongoPreflightOptions){
		"missing URI":           func(o *GatewayMongoPreflightOptions) { o.URI = "" },
		"missing database":      func(o *GatewayMongoPreflightOptions) { o.Database = ""; o.ConfirmDatabase = "" },
		"confirmation mismatch": func(o *GatewayMongoPreflightOptions) { o.ConfirmDatabase = "other" },
		"TLS missing":           func(o *GatewayMongoPreflightOptions) { o.URI = "mongodb://user:synthetic@mongo.example/doops_gateway" },
		"invalid scheme":        func(o *GatewayMongoPreflightOptions) { o.URI = "mysql://user:synthetic@db/doops_gateway" },
	} {
		t.Run(name, func(t *testing.T) {
			opts := base
			mutate(&opts)
			if err := ValidateGatewayMongoPreflightOptions(opts); err == nil {
				t.Fatal("expected validation failure")
			}
		})
	}
}

func TestRunGatewayMongoPreflightFailsClosedWithoutEndpoint(t *testing.T) {
	_, err := RunGatewayMongoPreflight(context.Background(), GatewayMongoPreflightOptions{
		URI:             "",
		Database:        "doops_gateway",
		ConfirmDatabase: "doops_gateway",
	})
	if err == nil || !strings.Contains(err.Error(), "gateway_mongodb_uri_missing") {
		t.Fatalf("error = %v, want missing URI", err)
	}
}
