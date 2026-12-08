package toxiproxy_test

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/dokimetest"
	"github.com/sollniss/dokime/x/toxiproxy"
)

type mixinSession struct {
	dokime.SessionBase[*mixinSession]
	toxiproxy.ProxyMixin
}

type fieldSession struct {
	dokime.SessionBase[*fieldSession]
	toxiproxy.ProxyMixin

	Direct toxiproxy.Proxy
}

func TestMixin_BindsEachSubTestAndWorker(t *testing.T) {
	var opened atomic.Int32
	upstream := httpUpstream(t)
	env := newMixinEnvironment(
		t,
		toxiproxy.WithUpstreamFunc("dependency", func(*testing.T, *dokime.UpstreamContext) (string, error) {
			opened.Add(1)
			return upstream, nil
		}),
	)
	env.Run(t, func(root *mixinSession) {
		if opened.Load() != 0 {
			t.Fatal("binding the mixin opened the proxy")
		}
		p := openMixinFromChild(t, root)
		parent := root.Proxy("dependency")
		if parent == p || parent.Name() != p.Name() {
			t.Fatal("the root lookup did not return a new handle for the proxy of the child lookup")
		}
		checkMixinWorkerCleanup(t, root, parent)
		assertHTTPForwarding(t, parent.Control())
	})
}

func TestMixin_DialerRoutesThroughProxy(t *testing.T) {
	t.Parallel()
	proxied, direct := httpUpstream(t), httpUpstream(t)
	env := newMixinEnvironment(t, toxiproxy.WithUpstream("dependency", proxied))
	env.Run(t, func(s *mixinSession) {
		dialer := s.Dialer("dependency")
		assertUpstreamVia(t, dialer.DialContext, "http://"+proxied)
		s.Proxy("dependency").WhileDown(func() {
			if _, err := getVia(t, dialer.DialContext, "http://"+proxied); err == nil {
				t.Error("dialer bypassed the proxy")
			}
			assertUpstreamVia(t, dialer.DialContext, "http://"+direct)
		})
	})
}

func TestMixin_UnboundPanics(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func()
		want string
	}{
		{"nil session", func() { toxiproxy.NewProxyMixin(nil) }, "a session mixin needs a session"},
		{"zero mixin proxy", func() { var mixin toxiproxy.ProxyMixin; mixin.Proxy("dependency") }, "a session mixin is not bound"},
		{"zero mixin dialer", func() { var mixin toxiproxy.ProxyMixin; mixin.Dialer("dependency") }, "a session mixin is not bound"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				message, ok := recover().(string)
				if !ok || !strings.Contains(message, tc.want) {
					t.Errorf("misuse panic = %q, want %q", message, tc.want)
				}
			}()
			tc.run()
		})
	}
}

func TestField_RebindsToSubTestsAndWorkers(t *testing.T) {
	env := newFieldEnvironment(t, toxiproxy.WithUpstream("dependency", httpUpstream(t)))
	env.Run(t, func(root *fieldSession) {
		rootFault := root.Direct.Add(toxiproxy.Latency(0, 0))
		var childFault string
		root.Run("child", func(t *testing.T, child *fieldSession) {
			if err := checkFieldRebinding(root, child); err != nil {
				t.Fatal(err)
			}
			childFault = child.Direct.Add(toxiproxy.Latency(0, 0)).Name()
			child.Run("grandchild", func(t *testing.T, grandchild *fieldSession) {
				if err := checkFieldRebinding(child, grandchild); err != nil {
					t.Fatal(err)
				}
				grandchild.Direct.Down()
				assertNotListening(t, root.Direct.Addr())
			})
			assertHTTPForwarding(t, child.Direct.Control())
		})
		got := summary(root.Direct.Control().History())
		if !slices.Contains(got, "remove "+childFault) || slices.Contains(got, "remove "+rootFault.Name()) {
			t.Fatalf("direct proxy field did not bind new fault cleanup to its child: %v", got)
		}
		for _, err := range root.Concurrent(3, func(_ dokime.TestingT, worker *fieldSession, _ int) error {
			if err := checkFieldRebinding(root, worker); err != nil {
				return err
			}
			worker.Direct.Add(toxiproxy.Latency(0, 0)).Remove()
			return nil
		}) {
			if err != nil {
				t.Error(err)
			}
		}
		assertHTTPForwarding(t, root.Direct.Control())
	})
}

type sessionFailure struct {
	name string
	stop func(*fieldSession, *controlErrorServer)
}

func TestProxy_FailureStopsOnlyItsScope(t *testing.T) {
	for _, tc := range []sessionFailure{
		{"ProxyMixin", func(s *fieldSession, _ *controlErrorServer) { s.Proxy("dependency").Add(toxiproxy.Toxic{}) }},
		{"Proxy", func(s *fieldSession, _ *controlErrorServer) { s.Direct.Add(toxiproxy.Toxic{}) }},
		// A worker uses the cleanup of its test, so the deferred call must
		// remove the fault before the other sub-tests run.
		{"Fault", func(s *fieldSession, server *controlErrorServer) {
			fault := s.Direct.Add(toxiproxy.Latency(0, 0))
			defer func() { _ = fault.Control().Remove() }()
			server.failNext(http.MethodDelete, "/proxies/*/toxics/*", false)
			fault.Remove()
		}},
		{"Outage", func(s *fieldSession, server *controlErrorServer) {
			outage := s.Direct.Down()
			defer func() { _ = outage.Control().Restore() }()
			server.failNext(http.MethodPost, "/proxies/*", false)
			outage.Restore()
		}},
	} {
		for _, mode := range []string{"child", "worker"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				checkSessionFailure(t, tc, mode)
			})
		}
	}
}

func TestMixinProxy_OpenFailureStopsOnlyWorker(t *testing.T) {
	var opened atomic.Int32
	env := newMixinEnvironment(t,
		toxiproxy.WithUpstreamFunc("broken", func(*testing.T, *dokime.UpstreamContext) (string, error) {
			opened.Add(1)
			return "", errors.New("dependency startup failed")
		}),
		toxiproxy.WithUpstream("healthy", httpUpstream(t)),
	)
	var invoked, returned, parentFinished bool
	failed, output := dokimetest.FailedOutput(func(nested *testing.T) {
		invoked, returned, parentFinished = false, false, false
		opened.Store(0)
		env.Run(nested, func(root *mixinSession) {
			if opened.Load() != 0 {
				t.Error("mixin opened the failing upstream before the worker lookup")
			}
			stopped := make(chan struct{})
			results := root.Concurrent(3, func(_ dokime.TestingT, worker *mixinSession, index int) int {
				if index == 0 {
					defer close(stopped)
					invoked = true
					worker.Proxy("broken")
					returned = true
					return -1
				}
				<-stopped
				worker.Proxy("healthy").Add(toxiproxy.Latency(0, 0)).Remove()
				return index
			})
			if !slices.Equal(results, []int{0, 1, 2}) {
				t.Errorf("failed lookup interrupted sibling workers: %v", results)
			}
			assertHTTPForwarding(nested, root.Proxy("healthy").Control())
		})
		parentFinished = true
	})
	if !failed || !invoked || returned || !parentFinished || opened.Load() != 1 {
		t.Fatalf("worker lookup: failed=%v, invoked=%v, returned=%v, parent finished=%v, opens=%d",
			failed, invoked, returned, parentFinished, opened.Load())
	}
	if !strings.Contains(output, "dependency startup failed") {
		t.Fatalf("lookup did not report its startup error:\n%s", output)
	}
}

func openMixinFromChild(t *testing.T, root *mixinSession) *toxiproxy.Proxy {
	t.Helper()
	var p *toxiproxy.Proxy
	var childFault string
	root.Run("first lookup in child", func(t *testing.T, child *mixinSession) {
		if child.ProxyMixin == root.ProxyMixin {
			t.Fatal("child inherited the parent's mixin binding")
		}
		p = child.Proxy("dependency")
		childFault = p.Add(toxiproxy.Latency(0, 0)).Name()
		child.Run("grandchild", func(t *testing.T, grandchild *mixinSession) {
			if grandchild.ProxyMixin == child.ProxyMixin {
				t.Fatal("grandchild inherited the child's mixin binding")
			}
			grandchild.Proxy("dependency").Down()
			assertNotListening(t, p.Addr())
		})
		assertHTTPForwarding(t, p.Control())
	})
	if p == nil {
		t.Fatal("child lookup did not return a proxy")
	}
	want := []string{"add " + childFault, "down 1", "restore 0", "remove " + childFault}
	if got := summary(p.Control().History()); !slices.Equal(got, want) {
		t.Fatalf("child and grandchild cleanup did not restore their faults: %v", got)
	}
	return p
}

func checkMixinWorkerCleanup(t *testing.T, root *mixinSession, parent *toxiproxy.Proxy) {
	t.Helper()
	parentFault := parent.Add(toxiproxy.Latency(0, 0))
	var workerFaults []string
	root.Run("worker owner", func(t *testing.T, child *mixinSession) {
		workerFaults = child.Concurrent(3, func(_ dokime.TestingT, worker *mixinSession, _ int) string {
			if worker.ProxyMixin == child.ProxyMixin {
				return ""
			}
			return worker.Proxy("dependency").Add(toxiproxy.Latency(0, 0)).Name()
		})
		for _, name := range workerFaults {
			if name == "" {
				t.Error("worker inherited the calling session's mixin binding")
			}
		}
	})
	got := summary(parent.Control().History())
	for _, name := range workerFaults {
		if !slices.Contains(got, "remove "+name) {
			t.Errorf("worker fault %q survived its calling test's cleanup: %v", name, got)
		}
	}
	if slices.Contains(got, "remove "+parentFault.Name()) {
		t.Fatal("child or worker cleanup removed the root's fault")
	}
}

func checkSessionFailure(t *testing.T, tc sessionFailure, mode string) {
	t.Helper()
	var invoked, returned, childFailed, siblingFinished, parentFinished bool
	failed := dokimetest.Failed(func(nested *testing.T) {
		invoked, returned, childFailed, siblingFinished, parentFinished = false, false, false, false, false
		server := newControlErrorServer(nested)
		env := newFieldEnvironment(nested, toxiproxy.WithUpstream("dependency", httpUpstream(nested),
			toxiproxy.WithClient(server.client)))
		env.Run(nested, func(root *fieldSession) {
			if mode == "child" {
				root.Run("child", func(childT *testing.T, child *fieldSession) {
					defer func() { childFailed = childT.Failed() }()
					invoked = true
					tc.stop(child, server)
					returned = true
				})
			} else {
				invoked, returned = checkFailfastWorkers(t, root, server, tc.stop)
			}
			root.Run("sibling", func(childT *testing.T, sibling *fieldSession) {
				assertHTTPForwarding(childT, sibling.Proxy("dependency").Control())
				siblingFinished = !childT.Failed()
			})
			assertHTTPForwarding(nested, root.Direct.Control())
		})
		parentFinished = true
	})
	if !failed || !invoked || returned || !parentFinished || !siblingFinished || mode == "child" && !childFailed {
		t.Fatalf("failure ownership: failed=%v, invoked=%v, returned=%v, child=%v, sibling=%v, parent=%v",
			failed, invoked, returned, childFailed, siblingFinished, parentFinished)
	}
}

func checkFailfastWorkers(
	t *testing.T,
	root *fieldSession,
	server *controlErrorServer,
	stop func(*fieldSession, *controlErrorServer),
) (bool, bool) {
	t.Helper()
	stopped := make(chan struct{})
	var invoked, returned bool
	results := root.Concurrent(3, func(_ dokime.TestingT, worker *fieldSession, index int) int {
		if index == 0 {
			defer close(stopped)
			invoked = true
			stop(worker, server)
			returned = true
			return -1
		}
		<-stopped
		worker.Proxy("dependency").Add(toxiproxy.Latency(0, 0)).Remove()
		return index
	})
	if !slices.Equal(results, []int{0, 1, 2}) {
		t.Errorf("worker failure stopped a sibling or returned: %v", results)
	}
	return invoked, returned
}

func checkFieldRebinding(parent, child *fieldSession) error {
	if child.Direct.Control() == parent.Direct.Control() ||
		child.Direct.Name() != parent.Direct.Name() {
		return errors.New("direct Proxy field did not rebind over the same network proxy")
	}
	return nil
}

func newMixinEnvironment(t *testing.T, opts ...dokime.EnvironmentOption) *dokime.EnvironmentOf[*mixinSession] {
	t.Helper()
	env, err := dokime.NewCustomEnvironment(func(*testing.T, *dokime.FactoryContext) *mixinSession {
		return &mixinSession{}
	}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func newFieldEnvironment(t *testing.T, opts ...dokime.EnvironmentOption) *dokime.EnvironmentOf[*fieldSession] {
	t.Helper()
	env, err := dokime.NewCustomEnvironment(func(*testing.T, *dokime.FactoryContext) *fieldSession {
		return &fieldSession{Direct: toxiproxy.Field("dependency")}
	}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return env
}
