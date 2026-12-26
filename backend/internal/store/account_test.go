package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

// accountDB is a database of its own, as the tests need to know every user there is.
func accountDB(t *testing.T) *Postgres {
	t.Helper()
	admin, databaseURL := openStoreTestDB(t)
	ctx := context.Background()
	schema := fmt.Sprintf("accounts_%d", time.Now().UnixNano())
	if _, err := admin.pool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.pool.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE") })
	db, err := NewPostgres(databaseURL + "&search_path=" + schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatal(err)
	}
	return db
}

func mustUser(t *testing.T, db *Postgres, id, role string, projects ...string) domain.User {
	t.Helper()
	u, err := db.CreateUser(context.Background(), domain.User{ID: id, DisplayName: "Name " + id, Role: role}, "hash-"+id, projects)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestFirstAdmin(t *testing.T) {
	db, ctx := accountDB(t), context.Background()
	for i, want := range []bool{true, false} {
		if has, err := db.HasUsers(ctx); err != nil || has == want {
			t.Fatalf("round %d: has users %v, %v", i, has, err)
		}
		if made, err := db.CreateFirstAdmin(ctx, "h", true); err != nil || made != want {
			t.Fatalf("round %d: made %v, %v", i, made, err)
		}
	}
	u, hash, err := db.GetLogin(ctx, "admin")
	if err != nil || hash != "h" || !u.IsAdmin() || !u.MustChangePassword || u.LastLoginAt != nil {
		t.Fatalf("%+v %q %v", u, hash, err)
	}
	if err := db.ApplySchema(ctx); err != nil {
		t.Errorf("schema a second time: %v", err)
	}
}

func TestSessions(t *testing.T) {
	db, ctx := accountDB(t), context.Background()
	mustUser(t, db, "root", "admin")
	mustUser(t, db, "minji", "user")
	later := time.Now().Add(time.Hour)
	login := func(token string, expires time.Time) {
		t.Helper()
		if err := db.CreateSession(ctx, "minji", "hash-minji", token, expires); err != nil {
			t.Fatal(err)
		}
	}
	works := func(token string, want bool) {
		t.Helper()
		u, err := db.SessionUser(ctx, token)
		if want && (err != nil || u.ID != "minji" || u.LastLoginAt == nil) || !want && !errors.Is(err, ErrNotFound) {
			t.Errorf("session %s: %+v %v, want it to work: %v", token, u, err, want)
		}
	}
	login("a", later)
	login("b", later)
	works("a", true)
	works("unknown", false)
	login("old", time.Now().Add(-time.Second))
	works("old", false)

	if err := db.DeleteSession(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	works("b", false)
	login("b", later)
	if err := db.ChangePassword(ctx, "minji", "outdated", "new", "b"); !errors.Is(err, ErrNotFound) {
		t.Errorf("change against a hash that is not there any more: %v", err)
	}
	works("a", true)
	if err := db.ChangePassword(ctx, "minji", "hash-minji", "new", "b"); err != nil {
		t.Fatal(err)
	}
	works("a", false)
	works("b", true)
	if err := db.CreateSession(ctx, "minji", "hash-minji", "c", later); !errors.Is(err, ErrNotFound) {
		t.Errorf("login with the password from before the change: %v", err)
	}
	if err := db.ResetPassword(ctx, "nobody", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("password of nobody: %v", err)
	}

	if u, err := db.UpdateUser(ctx, "minji", domain.UserUpdate{Disabled: ptr(true)}); err != nil || !u.Disabled {
		t.Fatalf("%+v %v", u, err)
	}
	works("b", false)
	if err := db.CreateSession(ctx, "minji", "new", "d", later); !errors.Is(err, ErrNotFound) {
		t.Errorf("login while disabled: %v", err)
	}
	if _, err := db.UpdateUser(ctx, "minji", domain.UserUpdate{Disabled: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	works("b", false)
}

// Logins clear expired sessions while a reset ends the user's own: neither may wait for the other for ever.
func TestLoginAndResetTogether(t *testing.T) {
	db, ctx := accountDB(t), context.Background()
	mustUser(t, db, "minji", "user")
	for round := range 30 {
		for i := range 5 {
			if _, err := db.pool.Exec(ctx, `INSERT INTO sessions (id_hash, user_id, expires_at) VALUES ($1, 'minji', now() - interval '1 minute')`, fmt.Sprintf("old-%d-%d", round, i)); err != nil {
				t.Fatal(err)
			}
		}
		errs := make(chan error, 3)
		for i := range 2 {
			go func() {
				errs <- db.CreateSession(ctx, "minji", "hash-minji", fmt.Sprintf("s-%d-%d", round, i), time.Now().Add(time.Hour))
			}()
		}
		go func() { errs <- db.ResetPassword(ctx, "minji", "hash-minji") }()
		for range 3 {
			if err := <-errs; err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		}
	}
}

func TestFirstAdminMayKeepPassword(t *testing.T) {
	for _, mustChange := range []bool{true, false} {
		db, ctx := accountDB(t), context.Background()
		if _, err := db.CreateFirstAdmin(ctx, "h", mustChange); err != nil {
			t.Fatal(err)
		}
		if u, _, err := db.GetLogin(ctx, "admin"); err != nil || u.MustChangePassword != mustChange {
			t.Errorf("must change %v: %+v %v", mustChange, u, err)
		}
	}
}

func TestLastAdmin(t *testing.T) {
	db, ctx := accountDB(t), context.Background()
	for round := range 10 {
		a, b := fmt.Sprintf("a%d", round), fmt.Sprintf("b%d", round)
		mustUser(t, db, a, "admin")
		mustUser(t, db, b, "admin")
		if round > 0 { // the one left over
			if _, err := db.pool.Exec(ctx, `UPDATE users SET disabled = true WHERE id NOT IN ($1, $2)`, a, b); err != nil {
				t.Fatal(err)
			}
		}
		errs := make(chan error, 2)
		go func() { _, err := db.UpdateUser(ctx, a, domain.UserUpdate{Disabled: ptr(true)}); errs <- err }()
		go func() { _, err := db.UpdateUser(ctx, b, domain.UserUpdate{Role: ptr("user")}); errs <- err }()
		first, second := <-errs, <-errs
		if (first == nil) == (second == nil) || !errors.Is(errors.Join(first, second), ErrLastAdmin) {
			t.Fatalf("round %d: %v, %v", round, first, second)
		}
	}
	if _, err := db.UpdateUser(ctx, "nobody", domain.UserUpdate{DisplayName: ptr("x")}); !errors.Is(err, ErrNotFound) {
		t.Errorf("nobody: %v", err)
	}
}

func TestProjectsAndMembers(t *testing.T) {
	db, ctx := accountDB(t), context.Background()
	mustUser(t, db, "root", "admin")
	minji := mustUser(t, db, "minji", "user", "platform", "platform")
	if len(minji.Projects) != 1 || minji.Projects[0] != (domain.ProjectRef{ID: "platform", Name: "Platform"}) || !minji.MustChangePassword {
		t.Errorf("%+v", minji)
	}
	if _, err := db.CreateUser(ctx, domain.User{ID: "minji", DisplayName: "x", Role: "user"}, "h", nil); !errors.Is(err, ErrUserIDTaken) {
		t.Errorf("same id: %v", err)
	}
	if _, err := db.CreateUser(ctx, domain.User{ID: "jun", DisplayName: "x", Role: "user"}, "h", []string{"data", "nope"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown project: %v", err)
	}
	if _, _, err := db.GetLogin(ctx, "jun"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a refused user was made: %v", err)
	}

	web, err := db.CreateProject(ctx, "web", "Web", "")
	if err != nil || web.ID != "web" || web.MemberCount != 0 {
		t.Fatalf("%+v %v", web, err)
	}
	if _, err := db.CreateProject(ctx, "web", "Other", ""); !errors.Is(err, ErrProjectIDTaken) {
		t.Errorf("same project id: %v", err)
	}
	if p, err := db.UpdateProject(ctx, "web", nil, ptr("pages")); err != nil || p.Name != "Web" || p.Description != "pages" {
		t.Errorf("%+v %v", p, err)
	}
	if _, err := db.UpdateProject(ctx, "nope", ptr("x"), nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("update of no project: %v", err)
	}

	mustUser(t, db, "jun", "user")
	if err := db.AddProjectMembers(ctx, "web", []string{"jun", "root"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("an admin as member: %v", err)
	}
	if err := db.AddProjectMembers(ctx, "nope", []string{"jun"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("member of no project: %v", err)
	}
	for range 2 {
		if err := db.AddProjectMembers(ctx, "web", []string{"jun", "minji"}); err != nil {
			t.Fatal(err)
		}
	}
	if members, err := db.ListProjectMembers(ctx, "web"); err != nil || len(members) != 2 || members[0].ID != "jun" {
		t.Errorf("%+v %v", members, err)
	}
	if p, err := db.GetProjectSummary(ctx, "web"); err != nil || p.MemberCount != 2 {
		t.Errorf("%+v %v", p, err)
	}
	for _, c := range []struct {
		project, user string
		admin, want   bool
	}{{"web", "jun", false, true}, {"data", "jun", false, false}, {"data", "root", true, true}, {"nope", "root", true, false}, {"", "root", true, false}} {
		if can, err := db.CanUseProject(ctx, c.project, c.user, c.admin); err != nil || can != c.want {
			t.Errorf("%+v: %v %v", c, can, err)
		}
	}
	if projects, err := db.ListUserProjects(ctx, "minji"); err != nil || len(projects) != 2 || projects[0].ID != "platform" {
		t.Errorf("%+v %v", projects, err)
	}
	if err := db.RemoveProjectMember(ctx, "web", "jun"); err != nil {
		t.Fatal(err)
	}
	if err := db.RemoveProjectMember(ctx, "web", "jun"); !errors.Is(err, ErrNotFound) {
		t.Errorf("remove twice: %v", err)
	}
	if can, _ := db.CanUseProject(ctx, "web", "jun", false); can {
		t.Error("still a member")
	}
}
