package api

import (
	"context"
	"testing"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestSubmitRejectsEmptyLaunchSpec(t *testing.T) {
	api := &RuntimeAPI{}
	_, err := api.Submit(context.Background(), &apiv1.SubmitRequest{
		IdempotencyKey: "k", ProjectId: "p", EnvironmentName: "env",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("got %v", err)
	}
}
