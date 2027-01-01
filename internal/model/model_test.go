package model

import (
	"strings"
	"testing"
)

func validRequest() CreateEnvironmentRequest {
	return CreateEnvironmentRequest{
		Name:       "demo-env",
		TemplateID: "tpl_demo",
		Resources: Resources{
			Requests: ResourceValues{CPUMilli: 500, MemoryMiB: 512, PIDs: 0},
			Limits:   ResourceValues{CPUMilli: 500, MemoryMiB: 512, PIDs: 256},
		},
		Lifecycle: Lifecycle{TTLSeconds: 3600, StopGracePeriodSeconds: 20},
	}
}

func TestCreateEnvironmentValidation(t *testing.T) {
	request := validRequest()
	if err := request.Validate(); err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}
}

func TestCreateEnvironmentRequiresNoOvercommit(t *testing.T) {
	request := validRequest()
	request.Resources.Limits.CPUMilli = 1000
	err := request.Validate()
	if err == nil || !strings.Contains(err.Error(), "requests to equal limits") {
		t.Fatalf("expected requests/limits validation error, got %v", err)
	}
}

func TestCreateEnvironmentRejectsReservedLabel(t *testing.T) {
	request := validRequest()
	request.Labels = map[string]string{"com.mianyu.environment.id": "spoofed"}
	if err := request.Validate(); err == nil {
		t.Fatal("expected reserved label validation error")
	}
}
