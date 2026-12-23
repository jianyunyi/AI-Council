package grpc

import (
	"context"
	"testing"

	grpcserver "google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestUnaryAuthInterceptorRejectsUnconfiguredToken(t *testing.T) {
	interceptor := unaryInterceptor(t, "")
	called := false
	_, err := interceptor(context.Background(), nil, &grpcserver.UnaryServerInfo{}, func(context.Context, any) (any, error) {
		called = true
		return "ok", nil
	})
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("status code = %v, want %v", status.Code(err), codes.Unauthenticated)
	}
	if called {
		t.Fatal("handler was called with authorization disabled")
	}
}

func TestUnaryAuthInterceptorRequiresAndAcceptsBearerToken(t *testing.T) {
	interceptor := unaryInterceptor(t, "secret")
	called := false
	handler := func(context.Context, any) (any, error) {
		called = true
		return "ok", nil
	}

	if _, err := interceptor(context.Background(), nil, &grpcserver.UnaryServerInfo{}, handler); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("missing token status = %v, want %v", status.Code(err), codes.Unauthenticated)
	}
	if called {
		t.Fatal("handler was called without a token")
	}

	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", "Bearer secret"))
	got, err := interceptor(ctx, nil, &grpcserver.UnaryServerInfo{}, handler)
	if err != nil {
		t.Fatalf("valid token returned error: %v", err)
	}
	if got != "ok" || !called {
		t.Fatalf("handler result = %v, called = %v", got, called)
	}
}

func unaryInterceptor(t *testing.T, expected string) grpcserver.UnaryServerInterceptor {
	t.Helper()
	return unaryAuthInterceptor(expected)
}
