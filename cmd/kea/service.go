package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/browser"
	"github.com/kobe148/kea-agent/internal/control"
	"github.com/kobe148/kea-agent/internal/httpapi"
)

const accessName = "access.local.json"

// initDir refuses to reuse an existing directory. A fresh token is never
// printed to stdout or copied into a command line by the server.
func initDir(dir string, workflowExamples bool, browserSite string) error {
	if browserSite != "" && (!browser.ValidHost(browserSite) || browserSite == browser.Lab) {
		return agent.ErrInput
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	token := rand.Text()
	owner := control.Account{Owner: agent.Owner{Tenant: "demo", Actor: "operator"}, TokenHash: control.TokenHash(token)}
	for _, ref := range []string{"order-42", "order-43", "order-44", "order-45", "order-46"} {
		owner.Read = append(owner.Read, control.Resource{Skill: "reconcile", Ref: ref})
	}
	owner.Read = append(owner.Read, control.Resource{Skill: "knowledge", Ref: "runbooks"}, control.Resource{Skill: "analytics", Ref: "payments"})
	owner.Read = append(owner.Read, control.Resource{Skill: "incident", Ref: "checkout"})
	owner.Read = append(owner.Read, control.Resource{Skill: "redis", Ref: "cache"}, control.Resource{Skill: "redis", Ref: "cache-gap"})
	owner.Read = append(owner.Read, control.Resource{Skill: "websocket", Ref: "echo"}, control.Resource{Skill: "websocket", Ref: "slow-echo"})
	owner.Read = append(owner.Read, control.Resource{Skill: "code_review", Ref: "batch"}, control.Resource{Skill: "code_review", Ref: "scoped"})
	for _, ref := range []string{"build-ok", "build-red", "build-partial"} {
		owner.Read = append(owner.Read, control.Resource{Skill: "delivery", Ref: ref})
	}
	// Only the specific synthetic exercises are granted on initialization.
	// Real exports require explicit owner grants in the private directory.
	for _, ex := range perpDemos {
		owner.Read = append(owner.Read, control.Resource{Skill: ex.Skill, Ref: ex.Ref})
	}
	if workflowExamples {
		addWorkflowExamples(&owner)
		owner.Read = append(owner.Read, control.Resource{Skill: browser.Skill, Ref: browser.Lab})
	}
	// A site grant makes a job eligible for pairing. Chrome still needs a
	// separate user gesture for every new document.
	if browserSite != "" {
		owner.Read = append(owner.Read, control.Resource{Skill: browser.Skill, Ref: browserSite})
	}
	reviewToken := rand.Text()
	reviewer := control.Account{Owner: agent.Owner{Tenant: "demo", Actor: "reviewer"}, TokenHash: control.TokenHash(reviewToken), Approve: []control.Resource{{Skill: "incident", Ref: "checkout"}}}
	b, err := json.Marshal([]control.Account{owner, reviewer})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, accessName), b, 0600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "owner.token"), []byte(token+"\n"), 0600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "reviewer.token"), []byte(reviewToken+"\n"), 0600); err != nil {
		return err
	}
	fmt.Printf("initialized %s (private access file, owner.token and reviewer.token)\n", dir)
	return nil
}

// readPrivate accepts a single bounded JSON document from the operator.
func readPrivate(path string, v any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > 1<<20 {
		return agent.ErrPolicy
	}
	b, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil || len(b) > 1<<20 || !presentValues(b) || json.Unmarshal(b, v, json.RejectUnknownMembers(true)) != nil {
		return agent.ErrPolicy
	}
	return nil
}

// Reject null at every nesting level. An explicit null model or source
// would otherwise be indistinguishable from an absent optional field.
func presentValues(data []byte) bool {
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.ReadToken()
		if err == io.EOF {
			return true
		}
		if err != nil || tok.Kind() == 'n' {
			return false
		}
	}
}

func loadAccess(dir string, a *control.Access) error {
	var accounts []control.Account
	if err := readPrivate(filepath.Join(dir, accessName), &accounts); err != nil {
		return err
	}
	return a.Replace(accounts)
}

// service shares the same composition root across API, workers and a
// one-step troubleshooting command. The server binds to loopback only.
func service(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	var confirmed bool
	var lostRun string
	if args[0] == "confirm-exit" {
		flags.StringVar(&lostRun, "run", "", "run ID of one lost agent")
		flags.BoolVar(&confirmed, "verified-stopped", false, "operator verified the process group stopped and checked its workspace")
	}
	var workflowExamples bool
	var browserSite string
	if args[0] == "init" {
		flags.BoolVar(&workflowExamples, "workflow-examples", false, "grant three synthetic investigations and the local Chrome exercise")
		flags.StringVar(&browserSite, "browser-site", "", "grant the operator one exact HTTPS hostname for interactive pairing")
	}
	dir := flags.String("dir", "var", "private data directory")
	addr := flags.String("addr", "127.0.0.1:8090", "loopback address and port")
	workers := flags.Int("workers", 2, "workers (0 for HTTP only)")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || *workers < 0 || *workers > 32 {
		return agent.ErrInput
	}
	if args[0] == "init" {
		return initDir(*dir, workflowExamples, browserSite)
	}
	st, err := os.Stat(*dir)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return errors.New("use kea init with a new private directory")
	}
	access := new(control.Access)
	if err := loadAccess(*dir, access); err != nil {
		return err
	}
	engine, err := buildEngine(*dir)
	if err != nil {
		return err
	}
	limits := control.DefaultLimits()
	if err := readPrivate(filepath.Join(*dir, "limits.local.json"), &limits); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var rules []control.Trigger
	// No timer runs in the server. Operator-approved sources deliver one
	// authenticated event or scheduled timestamp at a time.
	if args[0] == "serve" {
		if err := readPrivate(filepath.Join(*dir, "triggers.local.json"), &rules); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	s, err := control.OpenWithLimits(ctx, filepath.Join(*dir, "kea.sqlite"), access, engine, limits, rules...)
	if err != nil {
		return err
	}
	defer s.Close()
	if args[0] == "confirm-exit" {
		if !confirmed || lostRun == "" {
			return agent.ErrInput
		}
		return s.ConfirmExit(ctx, lostRun)
	}
	if args[0] == "step" {
		ok, err := s.WorkOne(ctx)
		if err != nil {
			return err
		}
		return printJSON(map[string]bool{"processed": ok})
	}
	ap, err := netip.ParseAddrPort(*addr)
	if err != nil || !ap.Addr().IsLoopback() {
		return errors.New("listen address must be a literal loopback IP and port")
	}
	ln, err := net.Listen("tcp", ap.String())
	if err != nil {
		return err
	}
	defer ln.Close()
	return serve(ctx, ln, s, access, *dir, *workers)
}

func serve(parent context.Context, ln net.Listener, s *control.Service, a *control.Access, dir string, n int) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	srv := &http.Server{Handler: httpapi.Handler(s, a), ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	reload := make(chan os.Signal, 1)
	signal.Notify(reload, syscall.SIGHUP)
	defer signal.Stop(reload)
	var workers sync.WaitGroup
	for range n {
		workers.Go(func() { work(ctx, s) })
	}
	result := make(chan error, 1)
	go func() { result <- srv.Serve(ln) }()
	fmt.Printf("Kea listening on http://%s with %d workers\n", ln.Addr(), n)
	var err error
serving:
	for {
		select {
		case <-ctx.Done():
			break serving
		case err = <-result:
			break serving
		case <-reload:
			if loadAccess(dir, a) != nil {
				fmt.Fprintln(os.Stderr, "permission reload rejected, previous directory retained")
			} else {
				fmt.Fprintln(os.Stderr, "permissions reloaded")
			}
		}
	}
	cancel()
	shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if closeErr := srv.Shutdown(shutdown); closeErr != nil {
		srv.Close()
		if err == nil {
			err = closeErr
		}
	}
	workers.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Keep idle polling bounded. Database errors back off without logging
// sensitive statements. A clean shutdown never starts another step.
func work(ctx context.Context, s *control.Service) {
	for ctx.Err() == nil {
		ok, err := s.WorkOne(ctx)
		if err == nil && ok {
			continue
		}
		delay := 100 * time.Millisecond
		if err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "worker error, backing off")
			delay = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}
