package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	runnergrpc "github.com/aicouncil/aicouncil/internal/runner/grpc"
	"github.com/aicouncil/aicouncil/internal/runner/idempotency"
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
	flag.Parse()
	owner, err := idempotency.AcquireOwner(*dbPath)
	if err != nil {
		panic(err)
	}
	defer owner.Close()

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
	pool, err := db.DB()
	if err != nil {
		panic(err)
	}
	defer pool.Close()
	if err := idempotency.NewWithDB(db).RecoverInterrupted(); err != nil {
		panic(err)
	}
	rpcService, err := runnergrpc.NewServiceWithDB(*workspaceRoot, db)
	if err != nil {
		panic(err)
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

	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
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
	<-shutdownDone
}
