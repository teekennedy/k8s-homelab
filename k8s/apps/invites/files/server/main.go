// Command invites runs the public invite service, or the provisioner that
// creates users for it.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"git.msng.to/teekennedy/k8s-homelab/invites/invite"
	"git.msng.to/teekennedy/k8s-homelab/invites/provisioner"
	"git.msng.to/teekennedy/k8s-homelab/invites/web"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// Each timeout is longer than the one it waits for, so that the cause of a
// delay is what gets reported.
const (
	bootstrapWait    = 40 * time.Second
	provisionTimeout = 60 * time.Second
	clientTimeout    = 65 * time.Second
	writeTimeout     = 75 * time.Second

	bootstrapPoll     = 2 * time.Second
	reconcileInterval = time.Minute
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		slog.Error("exiting", "error", err)
		stop()
		os.Exit(1) //nolint:gocritic // stop has already been called.
	}
}

func run(ctx context.Context, args []string) error {
	switch {
	case len(args) == 1 && args[0] == "serve":
		return serve(ctx)
	case len(args) == 2 && args[0] == "provision":
		return provision(ctx, args[1])
	default:
		return errors.New("usage: invites serve | invites provision CONFIG_FILE")
	}
}

// env returns the values of environment variables, which must all be set.
func env(names ...string) (map[string]string, error) {
	values := map[string]string{}
	for _, name := range names {
		value := os.Getenv(name)
		if value == "" {
			return nil, fmt.Errorf("%s is required", name)
		}
		values[name] = value
	}
	return values, nil
}

func serve(ctx context.Context) (err error) {
	vars, err := env(
		"ORIGIN", "PASSWORD_URL", "PROVISIONER_URL", "DATABASE",
		"OIDC_ISSUER", "OIDC_CLIENT_ID", "OIDC_CLIENT_SECRET", "ADMIN_GROUPS",
	)
	if err != nil {
		return err
	}
	adminGroups := strings.Split(vars["ADMIN_GROUPS"], ",")
	for i, group := range adminGroups {
		adminGroups[i] = strings.TrimSpace(group)
	}
	store, err := web.OpenStore(ctx, vars["DATABASE"])
	if err != nil {
		return fmt.Errorf("opening store: %w", err)
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	server, err := web.New(web.Options{
		Origin:      vars["ORIGIN"],
		PasswordURL: vars["PASSWORD_URL"],
		Auth: web.AuthConfig{
			Issuer:       vars["OIDC_ISSUER"],
			ClientID:     vars["OIDC_CLIENT_ID"],
			ClientSecret: vars["OIDC_CLIENT_SECRET"],
			AdminGroups:  adminGroups,
		},
		Store:       store,
		Provisioner: web.NewClient(vars["PROVISIONER_URL"], clientTimeout),
		Now:         time.Now,
	})
	if err != nil {
		return fmt.Errorf("creating server: %w", err)
	}
	handler, err := server.Handler()
	if err != nil {
		return fmt.Errorf("creating handler: %w", err)
	}
	return listen(ctx, handler)
}

func provision(ctx context.Context, configFile string) error {
	config, err := provisioner.LoadConfig(configFile)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	vars, err := env("LLDAP_USERNAME", "LLDAP_PASSWORD")
	if err != nil {
		return err
	}
	verifier, err := invite.NewVerifier(config.Origin, config.Signers, time.Now)
	if err != nil {
		return fmt.Errorf("loading signers: %w", err)
	}
	kubeConfig, err := rest.InClusterConfig()
	if err != nil {
		return fmt.Errorf("loading Kubernetes config: %w", err)
	}
	kubeConfig.Timeout = 10 * time.Second
	client, err := kubernetes.NewForConfig(kubeConfig)
	if err != nil {
		return fmt.Errorf("creating Kubernetes client: %w", err)
	}
	service, err := provisioner.New(provisioner.Options{
		Verifier:  verifier,
		Signers:   config.Signers,
		Allowed:   config.Groups,
		Reserved:  config.Reserved,
		Directory: provisioner.NewLLDAP(config.LLDAPURL, vars["LLDAP_USERNAME"], vars["LLDAP_PASSWORD"]),
		Cluster: &provisioner.Kube{
			Client: client, Namespace: config.Namespace, ConfigMap: config.ConfigMap, JobPrefix: config.JobPrefix,
		},
		Now:           time.Now,
		BootstrapWait: bootstrapWait,
		BootstrapPoll: bootstrapPoll,
	})
	if err != nil {
		return fmt.Errorf("creating provisioner: %w", err)
	}
	go reconcile(ctx, service)
	return listen(ctx, service.Handler(provisionTimeout))
}

func reconcile(ctx context.Context, service *provisioner.Service) {
	for {
		attempt, cancel := context.WithTimeout(ctx, provisionTimeout)
		if err := service.Reconcile(attempt); err != nil {
			slog.ErrorContext(ctx, "finishing interrupted redemptions", "error", err)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-time.After(reconcileInterval):
		}
	}
}

// listen serves until ctx is done, then lets requests in progress finish.
func listen(ctx context.Context, handler http.Handler) error {
	server := &http.Server{
		Addr:              ":8080",
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       2 * time.Minute, // Longer than Traefik's 90 seconds.
	}
	failed := make(chan error, 1)
	go func() { failed <- server.ListenAndServe() }()
	slog.InfoContext(ctx, "listening", "address", server.Addr)
	select {
	case err := <-failed:
		return fmt.Errorf("listening: %w", err)
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	if err := server.Shutdown(shutdown); err != nil {
		return fmt.Errorf("shutting down: %w", err)
	}
	return nil
}
