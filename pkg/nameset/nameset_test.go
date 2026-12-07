package nameset_test

import (
	"testing"

	"github.com/snapp-incubator/argocd-complementary-operator/pkg/nameset"
)

func TestNew(t *testing.T) {
	t.Parallel()

	t.Run("Creates non-nil nameset", func(t *testing.T) {
		t.Parallel()

		set := nameset.New[string]()
		_ = set.Len()
	})

	t.Run("Creates empty nameset", func(t *testing.T) {
		t.Parallel()

		set := nameset.New[string]()
		if set.Len() != 0 {
			t.Errorf("New() should create empty nameset, got length = %d", set.Len())
		}

		if set.Contains("anything") {
			t.Error("New() nameset should not contain any items")
		}
	})

	t.Run("Can add items immediately", func(t *testing.T) {
		t.Parallel()

		set := nameset.New[string]()

		// This tests that the internal map is initialized
		// If the map was nil, this would panic
		set.Add("item")

		if !set.Contains("item") {
			t.Error("Should be able to add items to new nameset")
		}

		if set.Len() != 1 {
			t.Errorf("After adding one item, length should be 1, got %d", set.Len())
		}
	})
}

func TestNew_Types(t *testing.T) {
	t.Parallel()

	stringSet := nameset.New[string]()
	if stringSet.Len() != 0 {
		t.Error("New[string]() should create empty set")
	}

	intSet := nameset.New[int]()
	if intSet.Len() != 0 {
		t.Error("New[int]() should create empty set")
	}

	boolSet := nameset.New[bool]()
	if boolSet.Len() != 0 {
		t.Error("New[bool]() should create empty set")
	}

	// Advanced: Test with custom type
	type UserID string

	userSet := nameset.New[UserID]()
	if userSet.Len() != 0 {
		t.Error("New[UserID]() should create empty set")
	}
}

func TestAdd(t *testing.T) {
	t.Parallel()

	set := nameset.New[string]()
	set.Add("foo")
	set.Add("foo")

	if !set.Contains("foo") {
		t.Fatal("Add should add element to nameset")
	}

	if set.Len() != 1 {
		t.Fatal("Only one item should exists for duplicate items in elements")
	}

	set.Add("bar")

	if set.Len() != 2 {
		t.Fatal("Adding multiple values failed")
	}
}

func TestRemove(t *testing.T) {
	t.Parallel()

	set := nameset.New[string]()
	set.Add("foo")
	set.Remove("foo")

	if set.Contains("foo") {
		t.Fatal("Remove didn't remove element")
	}

	if set.Len() != 0 {
		t.Fatal("Nameset items should be zero")
	}

	set.Remove("bar")

	if set.Len() != 0 {
		t.Fatal("Nameset items should be zero")
	}

	emptySet := nameset.New[string]()
	emptySet.Remove("anything")

	if emptySet.Len() != 0 {
		t.Fatal("Empty set should remain empty after Remove")
	}
}

func TestLen(t *testing.T) {
	t.Parallel()

	set := nameset.New[string]()

	// Empty set
	if got := set.Len(); got != 0 {
		t.Fatalf("Nameset length = %d, but want 0", got)
	}

	set.Add("foo") // After adding items

	if got := set.Len(); got != 1 {
		t.Fatalf("Nameset length = %d, but want 1", got)
	}

	set.Add("bar") // Update length after Add

	if got := set.Len(); got != 2 {
		t.Fatalf("Nameset length = %d, but want 2", got)
	}

	set.Add("bar") // Length doesn't increase on duplicate adds

	if got := set.Len(); got != 2 {
		t.Fatalf("Nameset length = %d, but want 2", got)
	}

	set.Remove("foo") // Already exists

	if got := set.Len(); got != 1 {
		t.Fatalf("Nameset length = %d, but want 1", got)
	}
}

func TestContains(t *testing.T) {
	t.Parallel()

	set := nameset.New[string]()

	if set.Contains("foo") {
		t.Fatal("Empty set should not contain anything")
	}

	set.Add("foo")

	if !set.Contains("foo") {
		t.Fatal("The set should contain foo after adding it")
	}

	if set.Contains("bar") {
		t.Fatal("The set should not contain bar which never added")
	}

	set.Remove("foo")

	if set.Contains("foo") {
		t.Fatal("The set should not contain foo after removing it")
	}
}

func TestAll(t *testing.T) {
	t.Parallel()

	set := nameset.New[int]()

	elements := []int{10, 11, 12}

	for _, i := range elements {
		set.Add(i)
	}

	validation := make(map[int]bool)
	for i := range set.All() {
		validation[i] = true
	}

	if len(validation) != len(elements) {
		t.Fatalf("all should iterate over all (%d) elements in the nameset", len(elements))
	}

	for _, i := range elements {
		if !validation[i] {
			t.Fatalf("all should iterate over all elements in the nameset, but it does not contain %d", i)
		}
	}
}

func TestAll_EarlyBreak(t *testing.T) {
	t.Parallel()

	set := nameset.New[int]()

	elements := []int{1, 2, 3, 4, 5}
	for _, i := range elements {
		set.Add(i)
	}

	validation := make(map[int]bool)
	for i := range set.All() {
		validation[i] = true
		if len(validation) == 2 {
			break
		}
	}

	if len(validation) != 2 {
		t.Errorf("Expected to iterate 2 times, got %d", len(validation))
	}
}

func TestFilter(t *testing.T) {
	t.Parallel()

	set := nameset.New[int]()

	elements := []int{10, 11, 12}
	filter := func(i int) bool {
		return i%2 == 0
	}
	elementsFiltered := make([]int, 0)

	for _, i := range elements {
		if filter(i) {
			elementsFiltered = append(elementsFiltered, i)
		}
	}

	for _, i := range elements {
		set.Add(i)
	}

	validation := make(map[int]bool)
	for i := range set.Filter(filter) {
		validation[i] = true
	}

	if len(validation) != len(elementsFiltered) {
		t.Fatalf("filter should iterate over all (%d) filtered elements in the nameset", len(elementsFiltered))
	}

	for _, i := range elementsFiltered {
		if !validation[i] {
			t.Fatalf("filter should iterate over all filtered elements in the nameset, but it does not contain %d", i)
		}
	}
}

func TestFilter_EarlyBreak(t *testing.T) {
	t.Parallel()

	set := nameset.New[int]()

	// Add elements
	elements := []int{2, 4, 6, 8, 10} // All even
	for _, i := range elements {
		set.Add(i)
	}

	// Filter for even numbers and break early
	filter := func(i int) bool {
		return i%2 == 0 // Only even numbers
	}

	count := 0
	for range set.Filter(filter) {
		count++
		if count == 2 {
			break // This makes yield return false, for coverage
		}
	}

	if count != 2 {
		t.Errorf("Expected to iterate 2 times, got %d", count)
	}
}
