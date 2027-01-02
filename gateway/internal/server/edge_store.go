package server

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const gatewayMongoEdgeRouteSeqDocID = "edge_route_seq"

func mongoEdgeRouteFromRecord(r mongoEdgeRouteRecord) agentserver.EdgeRoute {
	route := agentserver.EdgeRoute{
		ID:       r.ID,
		Hostname: r.Hostname,
		Cluster:  r.Cluster,
		Instance: r.Instance,
		Backend:  r.Backend,
		Mode:     r.Mode,
		Enabled:  r.Enabled,
		MaxConns: r.MaxConns,
		Note:     r.Note,
	}
	if r.CreatedAt != "" {
		route.CreatedAt, _ = agentserver.ParseTime(r.CreatedAt)
	}
	if r.UpdatedAt != "" {
		route.UpdatedAt, _ = agentserver.ParseTime(r.UpdatedAt)
	}
	return route
}

// seedMongoBuiltinSystemMCPServers ensures built-in system MCP servers exist
// and keep their core read/apply tool lists synced on boot.
func seedMongoBuiltinSystemMCPServers(ctx context.Context, s *MongoGatewayStore) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	if err := agentserver.ValidateCoreMCPContracts(); err != nil {
		return err
	}
	now := time.Now().UTC()
	nowMs := now.UnixMilli()
	skillsCol := s.Collection("skills")

	for _, spec := range builtinSystemMCPServers {
		if len(spec.Args) == 0 {
			return fmt.Errorf("builtin MCP server %q has no domain argument", spec.Slug)
		}
		contract, ok := agentserver.CoreMCPContractForDomain(spec.Args[len(spec.Args)-1])
		if !ok || contract.ServerSlug != spec.Slug {
			return fmt.Errorf("builtin MCP server %q has no matching core contract", spec.Slug)
		}
		readTools := agentserver.CoreMCPReadToolsForTarget(contract.Domain, true)
		applyTools := agentserver.CoreMCPApplyToolsForTarget(contract.Domain, true)

		var existing mongoSkillsAggregateDoc
		err := skillsCol.FindOne(ctx, bson.D{
			{Key: "kind", Value: "platform_mcp_server"},
			{Key: "mcp.slug", Value: spec.Slug},
		}).Decode(&existing)
		if err == nil {
			if existing.MCP.Scope == "system" {
				_, updErr := skillsCol.UpdateOne(
					ctx,
					bson.D{
						{Key: "kind", Value: "platform_mcp_server"},
						{Key: "mcp.slug", Value: spec.Slug},
						{Key: "mcp.scope", Value: "system"},
					},
					bson.D{{Key: "$set", Value: bson.D{
						{Key: "mcp.read_tools", Value: readTools},
						{Key: "mcp.apply_tools", Value: applyTools},
					}}},
				)
				if updErr != nil {
					return updErr
				}
			}
			continue
		}
		if !errors.Is(err, mongo.ErrNoDocuments) {
			return err
		}
		rec := platformMCPServerRecord{
			Slug:            spec.Slug,
			Name:            spec.Name,
			Description:     spec.Description,
			Scope:           "system",
			Transport:       spec.Transport,
			Command:         spec.Command,
			Args:            append([]string(nil), spec.Args...),
			TargetModes:     append([]string(nil), spec.TargetModes...),
			ReadTools:       readTools,
			ApplyTools:      applyTools,
			Enabled:         true,
			AutoStart:       spec.AutoStart,
			ToolTimeoutSecs: spec.ToolTimeoutSecs,
			OwnerID:         "system",
			OwnerName:       "系统内置",
			CreatedAtMs:     nowMs,
			UpdatedAtMs:     nowMs,
		}
		if _, insErr := skillsCol.InsertOne(ctx, buildMongoMCPServerDoc(rec, "{}", "{}", now)); insErr != nil && !mongo.IsDuplicateKeyError(insErr) {
			return insErr
		}
	}
	return nil
}
