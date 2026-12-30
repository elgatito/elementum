package library

import "testing"

// A movie and a show can have the same TMDB id, each has its own state.
func TestLibraryState(t *testing.T) {
	const id = 987001
	check := func(when string, movieIn, movieRemoved, showIn, showRemoved bool) {
		t.Helper()
		got := [4]bool{IsInLibrary(id, MovieType), wasRemoved(id, MovieType), IsInLibrary(id, ShowType), wasRemoved(id, ShowType)}
		if want := [4]bool{movieIn, movieRemoved, showIn, showRemoved}; got != want {
			t.Errorf("%s: movie in, movie removed, show in, show removed: %v, want %v", when, got, want)
		}
	}
	do := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check("nothing", false, false, false, false)
	do(updateDBItem(id, StateActive, MovieType, 0))
	check("movie added", true, false, false, false)
	do(updateBatchDBItem([]int{id}, StateActive, ShowType, id))
	do(deleteDBItem(id, MovieType, true, false))
	check("show added, movie removed", false, true, true, false)
	do(deleteDBItem(id, MovieType, true, true))
	do(deleteDBItem(id, ShowType, true, true))
	check("both purged", false, false, false, false)
}
