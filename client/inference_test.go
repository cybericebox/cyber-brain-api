package client_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/cybericebox/cyber-brain-api/chat"
	"github.com/cybericebox/cyber-brain-api/client"
	brainv2 "github.com/cybericebox/cyber-brain-api/gen/cybericebox/brain/v2"
)

func TestTheSourceOfTheModels(t *testing.T) {
	brain, c := connect(t)
	ctx := testContext(t)
	now, err := c.Inference(ctx)
	must(t, err)
	if list := now.GetRoleList(); len(list) != 2 || list[0].GetKey() != "first" || !list[0].GetMainModel() || !list[1].GetLeftOut() ||
		!list[1].GetNeedsPictures() || list[0].GetTitle()["en"] == "" || now.GetRoleGroups()[0].GetKey() != list[0].GetGroup() ||
		!slices.Equal(now.GetRoles(), []string{"first", "second"}) {
		t.Fatalf("the roles: %v", now)
	}
	if now.GetSource() != brainv2.InferenceSource_INFERENCE_SOURCE_DEFAULT || now.GetModel() != "default-model" || !now.GetChangeable() {
		t.Fatalf("at the start: %v", now)
	}

	anthropic := brainv2.InferenceProtocol_INFERENCE_PROTOCOL_ANTHROPIC
	first := client.InferenceChange{
		Protocol: &anthropic, BaseURL: new("https://models.example.org"), AccessKey: new(client.AccessKey("a-secret")), Model: new("big"),
		RoleModels: map[string]string{"first": "small"}, Preset: new("my-provider"),
	}
	set, err := c.SetInference(ctx, first, now.GetRevision())
	must(t, err)
	if set.GetSource() != brainv2.InferenceSource_INFERENCE_SOURCE_CLIENT || !set.GetKeySet() || set.GetRoleModels()["first"] != "small" ||
		set.GetPreset() != "my-provider" || set.GetRevision() == now.GetRevision() || brain.InferenceKey() != "a-secret" {
		t.Fatalf("set: %v", set)
	}
	if _, err = c.SetInference(ctx, client.InferenceChange{Model: new("x")}, now.GetRevision()); !errors.Is(err, chat.ErrConflict) {
		t.Fatalf("an old revision: %v", err)
	}

	// The key and the models change on their own.
	_, err = c.SetInference(ctx, client.InferenceChange{AccessKey: new(client.AccessKey("another"))}, "")
	must(t, err)
	set, err = c.SetInference(ctx, client.InferenceChange{Model: new("bigger"), RoleModels: map[string]string{}}, "")
	must(t, err)
	if brain.InferenceKey() != "another" || set.GetModel() != "bigger" || len(set.GetRoleModels()) != 0 || set.GetBaseUrl() != "https://models.example.org" {
		t.Fatalf("after two changes: %v", set)
	}

	brain.SetInferenceCheck(map[string]brainv2.InferenceProblem{"typo": brainv2.InferenceProblem_INFERENCE_PROBLEM_MODEL_UNKNOWN}, "bigger", "small")
	check, err := c.CheckInference(ctx, client.InferenceChange{RoleModels: map[string]string{"first": "typo"}})
	must(t, err)
	if len(check.GetChecks()) != 2 || check.GetChecks()[0].GetProblem() != 0 || check.GetChecks()[1].GetProblem() == 0 || len(check.GetOfferedModels()) != 2 {
		t.Fatalf("check: %v", check)
	}

	reset, err := c.ResetInference(ctx, "")
	must(t, err)
	if reset.GetSource() != brainv2.InferenceSource_INFERENCE_SOURCE_DEFAULT || brain.InferenceKey() != "" {
		t.Fatalf("reset: %v", reset)
	}
	brain.SetDefaultInference(nil)
	if now, err = c.Inference(ctx); err != nil || now.GetSource() != brainv2.InferenceSource_INFERENCE_SOURCE_NONE {
		t.Fatalf("without a default: %v %v", now, err)
	}
}

func TestARoleHasAServerOfItsOwn(t *testing.T) {
	brain, c := connect(t)
	ctx := testContext(t)
	openAI, anthropic := brainv2.InferenceProtocol_INFERENCE_PROTOCOL_OPENAI, brainv2.InferenceProtocol_INFERENCE_PROTOCOL_ANTHROPIC
	small := client.RoleServer{Protocol: openAI, BaseURL: "https://small.example", AccessKey: new(client.AccessKey("small-key")), Model: "small"}
	set, err := c.SetInference(ctx, client.InferenceChange{
		Protocol: &anthropic, BaseURL: new("https://big.example"), AccessKey: new(client.AccessKey("big-key")), Model: new("big"),
		RoleModels: map[string]string{"second": "at-the-main-server"}, RoleServers: map[string]client.RoleServer{"second": small},
	}, "")
	must(t, err)
	got := set.GetRoleServers()["second"]
	if got.GetBaseUrl() != small.BaseURL || got.GetProtocol() != openAI || got.GetModel() != "small" || !got.GetKeySet() ||
		len(set.GetRoleModels()) != 0 || brain.InferenceRoleKey("second") != "small-key" || brain.InferenceKey() != "big-key" {
		t.Fatalf("set: %v", set)
	}

	// The key stays at the same address, and goes to no other.
	small.AccessKey, small.Model = nil, "typo"
	change := client.InferenceChange{RoleServers: map[string]client.RoleServer{"second": small}}
	if _, err = c.SetInference(ctx, change, ""); err != nil || brain.InferenceRoleKey("second") != "small-key" {
		t.Fatalf("another model: %v", err)
	}
	small.BaseURL = "https://thief.example"
	change.RoleServers["second"] = small
	_, err = c.SetInference(ctx, change, "")
	if client.InferenceReasonOf(err) != client.InferenceKeyRequired || client.InferenceRoleOf(err) != "second" {
		t.Fatalf("another address: %v", err)
	}
	_, err = c.SetInference(ctx, client.InferenceChange{RoleServers: map[string]client.RoleServer{"cook": small}}, "")
	if client.InferenceReasonOf(err) != client.InferenceRoleUnknown || client.InferenceRoleOf(err) != "cook" {
		t.Fatalf("an unknown role: %v", err)
	}

	brain.SetInferenceCheck(map[string]brainv2.InferenceProblem{"typo": brainv2.InferenceProblem_INFERENCE_PROBLEM_MODEL_UNKNOWN})
	check, err := c.CheckInference(ctx, client.InferenceChange{})
	must(t, err)
	if all := check.GetChecks(); len(all) != 2 || all[0].GetRole() != "" || all[1].GetRole() != "second" || all[1].GetProblem() == 0 {
		t.Fatalf("check: %v", check)
	}

	// Another change leaves the servers of the roles alone; an empty map removes them.
	set, err = c.SetInference(ctx, client.InferenceChange{Model: new("bigger")}, "")
	if err != nil || len(set.GetRoleServers()) != 1 {
		t.Fatalf("%v %v", set, err)
	}
	set, err = c.SetInference(ctx, client.InferenceChange{RoleServers: map[string]client.RoleServer{}}, "")
	if err != nil || len(set.GetRoleServers()) != 0 || brain.InferenceRoleKey("second") != "" {
		t.Fatalf("%v %v", set, err)
	}
}

func TestARefusedSourceOfTheModelsSaysWhy(t *testing.T) {
	_, c := connect(t)
	ctx := testContext(t)
	openAI := brainv2.InferenceProtocol_INFERENCE_PROTOCOL_OPENAI
	key := client.AccessKey("k")
	good := client.InferenceChange{Protocol: &openAI, BaseURL: new("https://a.example"), AccessKey: &key, Model: new("m")}
	for want, spoil := range map[client.InferenceReason]func(*client.InferenceChange){
		client.InferenceProtocolRequired: func(c *client.InferenceChange) { c.Protocol = nil },
		client.InferenceAddressRequired:  func(c *client.InferenceChange) { c.BaseURL = nil },
		client.InferenceAddressInvalid:   func(c *client.InferenceChange) { c.BaseURL = new("http://a.example") },
		client.InferenceModelRequired:    func(c *client.InferenceChange) { c.Model = nil },
		client.InferenceKeyRequired:      func(c *client.InferenceChange) { c.AccessKey = nil },
		client.InferenceRoleUnknown:      func(c *client.InferenceChange) { c.RoleModels = map[string]string{"cook": "m"} },
	} {
		change := good
		spoil(&change)
		_, err := c.SetInference(ctx, change, "")
		if got := client.InferenceReasonOf(err); got != want || !errors.Is(err, chat.ErrBadRequest) {
			t.Errorf("%s: %q %v", want, got, err)
		}
	}
	_, err := c.SetInference(ctx, good, "")
	must(t, err)
	// The stored key does not go to another server.
	_, err = c.SetInference(ctx, client.InferenceChange{BaseURL: new("https://b.example")}, "")
	if client.InferenceReasonOf(err) != client.InferenceKeyRequired {
		t.Fatalf("a new address without a key: %v", err)
	}
	if client.InferenceReasonOf(nil) != "" || client.InferenceReasonOf(status.Error(codes.InvalidArgument, "")) != "" {
		t.Fatal("a reason out of nothing")
	}
}

func TestAnAccessKeyIsNotPrinted(t *testing.T) {
	role := client.RoleServer{AccessKey: new(client.AccessKey("a-secret")), Model: "m"}
	change := client.InferenceChange{
		AccessKey: new(client.AccessKey("a-secret")), Model: new("m"), RoleServers: map[string]client.RoleServer{"r": role},
	}
	for _, format := range []string{"%v", "%+v", "%#v", "%s", "%d"} {
		for _, what := range []any{change, &change, *change.AccessKey, role, &role} {
			if out := fmt.Sprintf(format, what); strings.Contains(out, "secret") {
				t.Errorf("%s: %s", format, out)
			}
		}
	}
}

// A client shows the roles it gets: another list needs no change of it.
func TestTheRolesAreTheServersOwn(t *testing.T) {
	brain, c := connect(t)
	ctx := testContext(t)
	brain.SetRoles([]*brainv2.Role{{Key: "cook", WithoutModel: &brainv2.Role_OtherRole{OtherRole: "waiter"}}, {Key: "waiter", NotInUse: true}})
	set, err := c.SetInference(ctx, client.InferenceChange{
		Protocol: new(brainv2.InferenceProtocol_INFERENCE_PROTOCOL_OPENAI), BaseURL: new("https://a.example"),
		AccessKey: new(client.AccessKey("k")), Model: new("m"), RoleModels: map[string]string{"cook": "small"},
	}, "")
	must(t, err)
	if set.GetRoleModels()["cook"] != "small" || set.GetRoleList()[0].GetOtherRole() != "waiter" || !set.GetRoleList()[1].GetNotInUse() {
		t.Fatalf("%v", set)
	}
	_, err = c.SetInference(ctx, client.InferenceChange{RoleModels: map[string]string{"first": "small"}}, "")
	if client.InferenceReasonOf(err) != client.InferenceRoleUnknown {
		t.Fatalf("a role the server does not have: %v", err)
	}
}

func TestTheStateOfTheServer(t *testing.T) {
	brain, c := connect(t)
	ctx := testContext(t)
	state, err := c.ServerState(ctx)
	must(t, err)
	if state.GetVersion() == "" || state.GetLimits().Awake != nil {
		t.Fatalf("at the start: %v", state)
	}
	brain.SetServerState(&brainv2.GetServerStateResponse{
		Version: "v1", Limits: &brainv2.Limits{Awake: new(int32(5)), RemoveAfter: durationpb.New(time.Hour)}, Usage: &brainv2.Usage{ChatsAwake: 2},
	})
	state, err = c.ServerState(ctx)
	must(t, err)
	if state.GetLimits().GetAwake() != 5 || state.GetLimits().GetRemoveAfter().AsDuration() != time.Hour || state.GetUsage().GetChatsAwake() != 2 {
		t.Fatalf("%v", state)
	}
}
