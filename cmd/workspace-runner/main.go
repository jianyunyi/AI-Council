package main

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aicouncil/aicouncil/internal/approval"
	runnergrpc "github.com/aicouncil/aicouncil/internal/runner/grpc"
	runnerv1 "github.com/aicouncil/aicouncil/internal/runner/rpc/generated"
	"github.com/aicouncil/aicouncil/internal/security/tlsconfig"
	storage "github.com/aicouncil/aicouncil/internal/storage/sqlite"
	transport "github.com/aicouncil/aicouncil/internal/transport/runner"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8081", "HTTP listen address")
	grpcListen := flag.String("grpc-listen", "127.0.0.1:9091", "gRPC listen address")
	workspaceRoot := flag.String("workspace-root", ".", "workspace root")
	dbPath := flag.String("db", ".data/runner.db", "SQLite database path")
	token := flag.String("token", "", "gRPC bearer token")
	tlsCert := flag.String("tls-cert", "", "TLS certificate file for gRPC (hot reloaded)")
	tlsKey := flag.String("tls-key", "", "TLS private key file for gRPC (hot reloaded)")
	insecureDev := flag.Bool("insecure-dev", false, "DANGER: run gRPC with no token (local development only)")
	trustedSingleUser := flag.Bool("trusted-single-user", false, "DANGER: enable workspace file access for trusted local single-user use; a user-trust exception, not a sandbox")
	allowCommandExecution := flag.Bool("allow-command-execution", false, "DANGER: allow arbitrary command and verification execution; also requires --trusted-single-user")
	flag.Parse()
	if *token == "" {
		*token = os.Getenv("RUNNER_TOKEN")
	}
	if *token == "" && !*insecureDev && os.Getenv("AICOUNCIL_INSECURE_DEV") != "1" {
		panic("refusing to start Runner gRPC without --token; pass --insecure-dev for local development only")
	}
	if *token == "" {
		fmt.Fprintln(os.Stderr, "WARNING: workspace-runner gRPC is running with NO TOKEN (insecure-dev). Never use this in production.")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	server := &http.Server{
		Addr:              *listen,
		Handler:           transport.NewRouterWithShutdown(*token, func(context.Context) { stop() }),
		ReadHeaderTimeout: 5 * time.Second,
	}
	db, err := storage.Open(*dbPath)
	if err != nil {
		panic(err)
	}
	rpcService, err := runnergrpc.NewServiceWithDB(*workspaceRoot, db)
	if err != nil {
		panic(err)
	}
	defer func() {
		if err := rpcService.Close(); err != nil {
			fmt.Fprintf(os.Stderr, "release Runner database lock: %v\n", err)
		}
	}()
	rpcService = rpcService.WithTrustedSingleUser(*trustedSingleUser).WithCommandExecutionEnabled(*allowCommandExecution)
	if rawKey := os.Getenv("AICOUNCIL_APPROVAL_SIGNING_KEY"); rawKey != "" {
		key, decodeErr := hex.DecodeString(rawKey)
		if decodeErr != nil || len(key) != 32 {
			panic("AICOUNCIL_APPROVAL_SIGNING_KEY must be exactly 64 hexadecimal characters")
		}
		signer, signerErr := approval.NewSigner(key)
		if signerErr != nil {
			panic(signerErr)
		}
		rpcService = rpcService.WithSigner(signer)
	}
	grpcOptions := []grpc.ServerOption{runnergrpc.UnaryAuthInterceptor(*token)}
	if (*tlsCert == "") != (*tlsKey == "") {
		panic("tls-cert and tls-key must be provided together")
	}
	if *tlsCert != "" {
		reloader, err := tlsconfig.New(*tlsCert, *tlsKey)
		if err != nil {
			panic(err)
		}
		grpcOptions = append(grpcOptions, grpc.Creds(credentials.NewTLS(reloader.Config())))
	}
	grpcServer := grpc.NewServer(grpcOptions...)
	runnerv1.RegisterWorkspaceRunnerServer(grpcServer, rpcService)
	grpcListener, err := net.Listen("tcp", *grpcListen)
	if err != nil {
		panic(err)
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
		grpcServer.GracefulStop()
	}()
	go func() {
		if err := grpcServer.Serve(grpcListener); err != nil {
			panic(err)
		}
	}()

	fmt.Printf("workspace-runner listening on %s\n", *listen)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		panic(err)
	}
}
