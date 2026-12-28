package moduletest

import (
	_ "embed"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// Depot is a module of a parts depot whose requests are signed with a token that is fetched
// with a refresh token, which works once and brings the next one.
//
//go:embed depot.yaml
var Depot string

// Shelves is the depot at the other end. A refresh token works once, and a token until the
// next one is given.
type Shelves struct {
	// Now is its clock, the machine's where it is nil.
	Now func() time.Time

	// Again has a refresh token work for good, and be the next one as well.
	Again bool

	// Rotate answers in its place whoever asks with a refresh token, where it is there and
	// says that it did. Took is told of every other request that was taken.
	Rotate func(w http.ResponseWriter, refresh string) bool
	Took   func(r *http.Request)

	mu     sync.Mutex
	good   []string // the refresh tokens that work still
	asked  []string
	token  string
	given  int
	misses int
}

// TokenLasts is how long a token of [Shelves] lives.
const TokenLasts = 12 * time.Hour

// Make is a person making a refresh token there.
func (s *Shelves) Make(refresh string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.good = append(s.good, refresh)
}

// Asked are the refresh tokens it was asked with, in order.
func (s *Shelves) Asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

// Misses is how many requests came with a token that it does not take.
func (s *Shelves) Misses() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.misses
}

// End ends the token it gave out last before its time.
func (s *Shelves) End() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token = "none"
}

func (s *Shelves) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/oauth/rotate") {
		s.rotate(w, r.FormValue("refresh_token"))
		return
	}
	s.mu.Lock()
	taken := r.Header.Get("Authorization") == "Bearer "+s.token
	if !taken {
		s.misses++
	}
	s.mu.Unlock()
	if !taken {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error": "no such token"}`)
		return
	}
	if s.Took != nil {
		s.Took(r)
	}
	fmt.Fprint(w, `{"id": "depot-1"}`)
}

func (s *Shelves) rotate(w http.ResponseWriter, refresh string) {
	s.mu.Lock()
	s.asked = append(s.asked, refresh)
	s.mu.Unlock()
	if s.Rotate != nil && s.Rotate(w, refresh) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.Index(s.good, refresh)
	if i < 0 {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error": "the refresh token was used already"}`)
		return
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	s.given++
	s.token = fmt.Sprintf("access-%03d", s.given)
	if !s.Again {
		refresh = fmt.Sprintf("refresh-%03d", s.given)
		s.good[i] = refresh
	}
	fmt.Fprintf(w, `{"token": %q, "refresh_token": %q, "ends": %q}`, s.token, refresh, now().Add(TokenLasts).UTC().Format(time.RFC3339))
}
