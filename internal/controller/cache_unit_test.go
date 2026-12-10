package controller

import (
	"slices"
	"sync"
	"testing"

	"github.com/snapp-incubator/argocd-complementary-operator/pkg/nameset"
)

const (
	cacheNsA   = "ns-a"
	cacheNsB   = "ns-b"
	cacheNsC   = "ns-c"
	cacheProj1 = "proj-1"
	cacheProj2 = "proj-2"
	cacheProj3 = "proj-3"
)

func newTestCache() *SafeNsCache {
	return &SafeNsCache{
		projects:   make(map[string]nameset.Nameset[string]),
		namespaces: make(map[string]nameset.Nameset[string]),
		sources:    make(map[string]nameset.Nameset[string]),
		lock:       sync.RWMutex{},
		initOnce:   sync.Once{},
		initErr:    nil,
	}
}

func TestSafeNsCache_JoinProject(t *testing.T) {
	t.Parallel()

	t.Run("join adds namespace to project and project to namespace", func(t *testing.T) {
		t.Parallel()

		cache := newTestCache()
		cache.JoinProject(cacheNsA, cacheProj1)

		projects := cache.GetProjects(cacheNsA)
		if len(projects) != 1 || projects[0] != cacheProj1 {
			t.Errorf("expected projects [proj-1], got %v", projects)
		}

		namespaces := cache.GetNamespaces(cacheProj1)
		if len(namespaces) != 1 || namespaces[0] != cacheNsA {
			t.Errorf("expected namespaces [ns-a], got %v", namespaces)
		}
	})

	t.Run("join multiple namespaces to same project", func(t *testing.T) {
		t.Parallel()

		cache := newTestCache()
		cache.JoinProject(cacheNsA, cacheProj1)
		cache.JoinProject(cacheNsB, cacheProj1)
		cache.JoinProject(cacheNsC, cacheProj1)

		namespaces := cache.GetNamespaces(cacheProj1)
		slices.Sort(namespaces)

		if len(namespaces) != 3 {
			t.Fatalf("expected 3 namespaces, got %d", len(namespaces))
		}

		expected := []string{cacheNsA, cacheNsB, cacheNsC}
		for i, ns := range expected {
			if namespaces[i] != ns {
				t.Errorf("index %d: expected %q, got %q", i, ns, namespaces[i])
			}
		}
	})

	t.Run("join same namespace to multiple projects", func(t *testing.T) {
		t.Parallel()

		cache := newTestCache()
		cache.JoinProject(cacheNsA, cacheProj1)
		cache.JoinProject(cacheNsA, cacheProj2)

		projects := cache.GetProjects(cacheNsA)
		slices.Sort(projects)

		if len(projects) != 2 {
			t.Fatalf("expected 2 projects, got %d", len(projects))
		}

		expected := []string{cacheProj1, cacheProj2}
		for i, p := range expected {
			if projects[i] != p {
				t.Errorf("index %d: expected %q, got %q", i, p, projects[i])
			}
		}
	})

	t.Run("duplicate join is idempotent", func(t *testing.T) {
		t.Parallel()

		cache := newTestCache()
		cache.JoinProject(cacheNsA, cacheProj1)
		cache.JoinProject(cacheNsA, cacheProj1)

		projects := cache.GetProjects(cacheNsA)
		if len(projects) != 1 {
			t.Errorf("expected 1 project after duplicate join, got %d", len(projects))
		}

		namespaces := cache.GetNamespaces(cacheProj1)
		if len(namespaces) != 1 {
			t.Errorf("expected 1 namespace after duplicate join, got %d", len(namespaces))
		}
	})
}

func TestSafeNsCache_LeaveProject(t *testing.T) {
	t.Parallel()
	t.Run("leave removes namespace from project", func(t *testing.T) {
		t.Parallel()

		cache := newTestCache()
		cache.JoinProject(cacheNsA, cacheProj1)
		cache.LeaveProject(cacheNsA, cacheProj1)

		projects := cache.GetProjects(cacheNsA)
		if len(projects) != 0 {
			t.Errorf("expected 0 projects after leave, got %v", projects)
		}

		namespaces := cache.GetNamespaces(cacheProj1)
		if len(namespaces) != 0 {
			t.Errorf("expected 0 namespaces after leave, got %v", namespaces)
		}
	})

	t.Run("leave non-existent membership is safe", func(t *testing.T) {
		t.Parallel()

		cache := newTestCache()
		// Should not panic
		cache.LeaveProject(cacheNsA, cacheProj1)

		projects := cache.GetProjects(cacheNsA)
		if len(projects) != 0 {
			t.Errorf("expected 0 projects, got %v", projects)
		}
	})

	t.Run("leave only removes specified pair", func(t *testing.T) {
		t.Parallel()

		cache := newTestCache()
		cache.JoinProject(cacheNsA, cacheProj1)
		cache.JoinProject(cacheNsA, cacheProj2)
		cache.JoinProject(cacheNsB, cacheProj1)

		cache.LeaveProject(cacheNsA, cacheProj1)

		// ns-a should still be in proj-2
		projects := cache.GetProjects(cacheNsA)
		if len(projects) != 1 || projects[0] != cacheProj2 {
			t.Errorf("expected [proj-2], got %v", projects)
		}

		// proj-1 should still have ns-b
		namespaces := cache.GetNamespaces(cacheProj1)
		if len(namespaces) != 1 || namespaces[0] != cacheNsB {
			t.Errorf("expected [ns-b], got %v", namespaces)
		}
	})
}

func TestSafeNsCache_ForgetNamespace(t *testing.T) {
	t.Parallel()

	t.Run("forget removes the namespace from every project and source", func(t *testing.T) {
		t.Parallel()

		cache := newTestCache()
		cache.JoinProject(cacheNsA, cacheProj2)
		cache.JoinProject(cacheNsA, cacheProj1)
		cache.JoinProject(cacheNsB, cacheProj1)
		cache.TrustSource(cacheNsA, cacheProj3)
		cache.TrustSource(cacheNsB, cacheProj3)

		affected := cache.ForgetNamespace(cacheNsA)
		if !slices.Equal(affected, []string{cacheProj1, cacheProj2, cacheProj3}) {
			t.Errorf("expected [proj-1 proj-2 proj-3], got %v", affected)
		}

		if projects := cache.GetProjects(cacheNsA); len(projects) != 0 {
			t.Errorf("expected no projects for ns-a, got %v", projects)
		}

		if namespaces := cache.GetNamespaces(cacheProj1); !slices.Equal(namespaces, []string{cacheNsB}) {
			t.Errorf("expected [ns-b] in proj-1, got %v", namespaces)
		}

		if namespaces := cache.GetNamespaces(cacheProj2); len(namespaces) != 0 {
			t.Errorf("expected no namespaces in proj-2, got %v", namespaces)
		}

		if sources := cache.GetSources(cacheProj3); !slices.Equal(sources, []string{cacheNsB}) {
			t.Errorf("expected [ns-b] as proj-3 sources, got %v", sources)
		}
	})

	t.Run("forget an unknown namespace is safe", func(t *testing.T) {
		t.Parallel()

		cache := newTestCache()

		if affected := cache.ForgetNamespace(cacheNsA); len(affected) != 0 {
			t.Errorf("expected no affected projects, got %v", affected)
		}
	})
}

func TestSafeNsCache_GettersAreSorted(t *testing.T) {
	t.Parallel()

	cache := newTestCache()

	for _, ns := range []string{"ns-d", cacheNsB, "ns-e", cacheNsA, cacheNsC} {
		cache.JoinProject(ns, cacheProj1)
		cache.TrustSource(ns, cacheProj1)
	}

	for _, proj := range []string{cacheProj3, cacheProj2} {
		cache.JoinProject(cacheNsA, proj)
	}

	want := []string{cacheNsA, cacheNsB, cacheNsC, "ns-d", "ns-e"}

	// Map iteration order changes from call to call, so a few calls catch an unsorted result.
	for range 20 {
		if got := cache.GetNamespaces(cacheProj1); !slices.Equal(got, want) {
			t.Fatalf("GetNamespaces: expected %v, got %v", want, got)
		}

		if got := cache.GetSources(cacheProj1); !slices.Equal(got, want) {
			t.Fatalf("GetSources: expected %v, got %v", want, got)
		}

		if got := cache.GetProjects(cacheNsA); !slices.Equal(got, []string{cacheProj1, cacheProj2, cacheProj3}) {
			t.Fatalf("GetProjects: expected [proj-1 proj-2 proj-3], got %v", got)
		}
	}
}

func TestSafeNsCache_TrustSource(t *testing.T) {
	t.Parallel()
	t.Run("trust adds source for project", func(t *testing.T) {
		t.Parallel()

		cache := newTestCache()
		cache.TrustSource("source-ns", cacheProj1)

		sources := cache.GetSources(cacheProj1)
		if len(sources) != 1 || sources[0] != "source-ns" {
			t.Errorf("expected sources [source-ns], got %v", sources)
		}
	})

	t.Run("trust multiple sources for same project", func(t *testing.T) {
		t.Parallel()

		cache := newTestCache()
		cache.TrustSource("source-ns-1", cacheProj1)
		cache.TrustSource("source-ns-2", cacheProj1)

		sources := cache.GetSources(cacheProj1)
		slices.Sort(sources)

		if len(sources) != 2 {
			t.Fatalf("expected 2 sources, got %d", len(sources))
		}

		expected := []string{"source-ns-1", "source-ns-2"}
		for i, s := range expected {
			if sources[i] != s {
				t.Errorf("index %d: expected %q, got %q", i, s, sources[i])
			}
		}
	})

	t.Run("duplicate trust is idempotent", func(t *testing.T) {
		t.Parallel()

		cache := newTestCache()
		cache.TrustSource("source-ns", cacheProj1)
		cache.TrustSource("source-ns", cacheProj1)

		sources := cache.GetSources(cacheProj1)
		if len(sources) != 1 {
			t.Errorf("expected 1 source after duplicate trust, got %d", len(sources))
		}
	})
}

func TestSafeNsCache_UnTrustSource(t *testing.T) {
	t.Parallel()
	t.Run("untrust removes source for project", func(t *testing.T) {
		t.Parallel()

		cache := newTestCache()
		cache.TrustSource("source-ns", cacheProj1)
		cache.UnTrustSource("source-ns", cacheProj1)

		sources := cache.GetSources(cacheProj1)
		if len(sources) != 0 {
			t.Errorf("expected 0 sources after untrust, got %v", sources)
		}
	})

	t.Run("untrust non-existent source is safe", func(t *testing.T) {
		t.Parallel()

		cache := newTestCache()
		// Should not panic
		cache.UnTrustSource("source-ns", cacheProj1)
	})

	t.Run("untrust only removes specified source-project pair", func(t *testing.T) {
		t.Parallel()

		cache := newTestCache()
		cache.TrustSource("source-ns", cacheProj1)
		cache.TrustSource("source-ns", cacheProj2)

		cache.UnTrustSource("source-ns", cacheProj1)

		sources1 := cache.GetSources(cacheProj1)
		if len(sources1) != 0 {
			t.Errorf("expected 0 sources for proj-1, got %v", sources1)
		}

		sources2 := cache.GetSources(cacheProj2)
		if len(sources2) != 1 || sources2[0] != "source-ns" {
			t.Errorf("expected [source-ns] for proj-2, got %v", sources2)
		}
	})
}

func TestSafeNsCache_GetProjects_UnknownNamespace(t *testing.T) {
	t.Parallel()

	cache := newTestCache()

	projects := cache.GetProjects("unknown-ns")
	if projects == nil {
		t.Error("expected non-nil empty slice, got nil")
	}

	if len(projects) != 0 {
		t.Errorf("expected 0 projects for unknown namespace, got %v", projects)
	}
}

func TestSafeNsCache_GetNamespaces_UnknownProject(t *testing.T) {
	t.Parallel()

	cache := newTestCache()

	namespaces := cache.GetNamespaces("unknown-proj")
	if namespaces == nil {
		t.Error("expected non-nil empty slice, got nil")
	}

	if len(namespaces) != 0 {
		t.Errorf("expected 0 namespaces for unknown project, got %v", namespaces)
	}
}

func TestSafeNsCache_GetSources_UnknownProject(t *testing.T) {
	t.Parallel()

	cache := newTestCache()

	sources := cache.GetSources("unknown-proj")
	if len(sources) != 0 {
		t.Errorf("expected 0 sources for unknown project, got %v", sources)
	}
}

func TestSafeNsCache_ConcurrentAccess(t *testing.T) {
	t.Parallel()

	cache := newTestCache()

	const (
		goroutines = 50
		operations = 100
	)

	var wg sync.WaitGroup
	wg.Add(goroutines)

	for i := range goroutines {
		go func(id int) {
			defer wg.Done()

			ns := "ns-" + string(rune('a'+id%10))
			proj := "proj-" + string(rune('0'+id%5))

			for range operations {
				cache.JoinProject(ns, proj)
				cache.GetProjects(ns)
				cache.GetNamespaces(proj)
				cache.TrustSource(ns, proj)
				cache.GetSources(proj)
				cache.LeaveProject(ns, proj)
				cache.UnTrustSource(ns, proj)
				cache.ForgetNamespace(ns)
			}
		}(i)
	}

	wg.Wait()
	// If we get here without data races or panics, the test passes.
}
