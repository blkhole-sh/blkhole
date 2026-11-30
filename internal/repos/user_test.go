package repos

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	appdb "github.com/blkhole-sh/blkhole/internal/db"
	"github.com/blkhole-sh/blkhole/internal/model"
)

func setupUserTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := appdb.Open(filepath.Join(t.TempDir(), "users.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := appdb.Init(db); err != nil {
		db.Close()
		t.Fatal(err)
	}

	return db
}

func TestUserRepo_Create(t *testing.T) {
	db := setupUserTestDB(t)
	defer db.Close()

	repo := NewUserRepo(db)

	user := &model.User{
		Name:         "John Doe",
		Email:        "john.doe@example.com",
		PasswordHash: "hashed_password",
	}

	err := repo.Create(user)
	if err != nil {
		t.Fatalf("Failed to create user: %v", err)
	}

	if user.Timezone != "UTC" {
		t.Errorf("timezone = %q, want UTC", user.Timezone)
	}
	if user.ID == 0 {
		t.Errorf("Expected user ID to be populated, got 0")
	}

	// Verify insertion
	var count int
	err = db.QueryRow("SELECT COUNT(*) FROM user WHERE id = ?", user.ID).Scan(&count)
	if err != nil {
		t.Fatalf("Failed to verify user creation: %v", err)
	}
	if count != 1 {
		t.Errorf("Expected 1 user, got %d", count)
	}
}

func TestUserRepo_Update(t *testing.T) {
	db := setupUserTestDB(t)
	defer db.Close()

	repo := NewUserRepo(db)

	// Create initial user
	user := &model.User{
		Name:         "Jane Doe",
		Email:        "jane.doe@example.com",
		PasswordHash: "hash1",
	}
	if err := repo.Create(user); err != nil {
		t.Fatalf("Failed to setup test user: %v", err)
	}

	// Update user
	user.Name = "Jane Smith"
	user.Email = "jane.smith@example.com"
	user.Timezone = "America/New_York"
	user.PasswordHash = "hash2"

	err := repo.Update(user.ID, user)
	if err != nil {
		t.Fatalf("Failed to update user: %v", err)
	}

	// Verify update
	var name, email, pass, timezone string
	err = db.QueryRow("SELECT name, email, password_hash, timezone FROM user WHERE id = ?", user.ID).Scan(&name, &email, &pass, &timezone)
	if err != nil {
		t.Fatalf("Failed to verify user update: %v", err)
	}

	if timezone != "America/New_York" {
		t.Errorf("updated timezone = %q", timezone)
	}
	if name != "Jane Smith" || email != "jane.smith@example.com" || pass != "hash2" {
		t.Errorf("User details not updated correctly. Got Name: %s, Email: %s, Pass: %s", name, email, pass)
	}
}

func TestUserRepo_Delete(t *testing.T) {
	db := setupUserTestDB(t)
	defer db.Close()

	repo := NewUserRepo(db)

	user := &model.User{
		Name:         "Alice",
		Email:        "alice@example.com",
		PasswordHash: "hash",
	}
	if err := repo.Create(user); err != nil {
		t.Fatalf("Failed to setup test user: %v", err)
	}

	err := repo.Delete(user.ID)
	if err != nil {
		t.Fatalf("Failed to delete user: %v", err)
	}

	// Verify deletion
	var count int
	err = db.QueryRow("SELECT COUNT(*) FROM user WHERE id = ?", user.ID).Scan(&count)
	if err != nil {
		t.Fatalf("Failed to verify user deletion: %v", err)
	}
	if count != 0 {
		t.Errorf("Expected 0 users after deletion, got %d", count)
	}
}

func TestUserRepo_FindByIDAndEmail(t *testing.T) {
	db := setupUserTestDB(t)
	defer db.Close()

	repo := NewUserRepo(db)

	user := &model.User{
		Name:         "Bob",
		Timezone:     "Europe/Berlin",
		Email:        "bob@example.com",
		PasswordHash: "hash",
	}
	if err := repo.Create(user); err != nil {
		t.Fatalf("Failed to setup test user: %v", err)
	}

	// Add relations to verify LoadRelations
	if _, err := db.Exec("INSERT INTO device (id, hash, name, os, user_id) VALUES (1, 'hash1', 'dev1', 'macOS', ?)", user.ID); err != nil {
		t.Fatalf("Failed to insert device: %v", err)
	}
	if _, err := db.Exec("INSERT INTO list (id, name, user_id) VALUES (1, 'list1', ?)", user.ID); err != nil {
		t.Fatalf("Failed to insert list: %v", err)
	}
	if _, err := db.Exec("INSERT INTO schedule (id, name, start_time, end_time, days, user_id) VALUES (1, 'sched1', '08:00', '17:00', 127, ?)", user.ID); err != nil {
		t.Fatalf("Failed to insert schedule: %v", err)
	}

	// Test FindByID
	foundUser, err := repo.FindByID(user.ID)
	if err != nil {
		t.Fatalf("FindByID failed: %v", err)
	}

	if foundUser.Name != user.Name || foundUser.Email != user.Email || foundUser.PasswordHash != user.PasswordHash || foundUser.Timezone != user.Timezone {
		t.Errorf("FindByID returned wrong user data")
	}

	if len(foundUser.DeviceIDs) != 1 || foundUser.DeviceIDs[0] != 1 {
		t.Errorf("FindByID failed to load DeviceIDs correctly. Got: %v", foundUser.DeviceIDs)
	}
	if len(foundUser.ListIDs) != 1 || foundUser.ListIDs[0] != 1 {
		t.Errorf("FindByID failed to load ListIDs correctly. Got: %v", foundUser.ListIDs)
	}
	if len(foundUser.ScheduleIDs) != 1 || foundUser.ScheduleIDs[0] != 1 {
		t.Errorf("FindByID failed to load ScheduleIDs correctly. Got: %v", foundUser.ScheduleIDs)
	}

	// Test FindByEmail
	foundUserByEmail, err := repo.FindByEmail(user.Email)
	if err != nil {
		t.Fatalf("FindByEmail failed: %v", err)
	}

	if foundUserByEmail.ID != user.ID || foundUserByEmail.Timezone != user.Timezone {
		t.Errorf("FindByEmail returned wrong user ID or timezone")
	}

	// Verify NotFound errors
	_, err = repo.FindByID(999)
	if err == nil {
		t.Errorf("FindByID for non-existent user should return error")
	}

	_, err = repo.FindByEmail("nonexistent@example.com")
	if err == nil {
		t.Errorf("FindByEmail for non-existent user should return error")
	}
}

func TestUserRepo_LoadEmptyRelations(t *testing.T) {
	db := setupUserTestDB(t)
	defer db.Close()

	repo := NewUserRepo(db)

	user := &model.User{
		Name:         "Empty User",
		Email:        "empty@example.com",
		PasswordHash: "hash",
	}
	if err := repo.Create(user); err != nil {
		t.Fatalf("Failed to setup test user: %v", err)
	}

	// Load relations for a user without devices, lists, or schedules
	err := repo.LoadRelations(user)
	if err != nil {
		t.Fatalf("Failed to load empty relations: %v", err)
	}

	if user.DeviceIDs == nil || len(user.DeviceIDs) != 0 {
		t.Errorf("Expected empty device IDs slice, got %v", user.DeviceIDs)
	}
	if user.ListIDs == nil || len(user.ListIDs) != 0 {
		t.Errorf("Expected empty list IDs slice, got %v", user.ListIDs)
	}
	if user.ScheduleIDs == nil || len(user.ScheduleIDs) != 0 {
		t.Errorf("Expected empty schedule IDs slice, got %v", user.ScheduleIDs)
	}
}

func TestUserRepo_NormalizedEmail(t *testing.T) {
	db := setupUserTestDB(t)
	defer db.Close()
	repo := NewUserRepo(db)
	owner := &model.User{Email: "\tA@Example.com ", PasswordHash: "one"}
	other := &model.User{Email: "b@example.com", PasswordHash: "two"}
	for _, u := range []*model.User{owner, other} {
		if err := repo.Create(u); err != nil {
			t.Fatal(err)
		}
	}
	if owner.Email != "a@example.com" {
		t.Fatalf("created email = %q", owner.Email)
	}
	if err := repo.Update(other.ID, &model.User{Email: " A@example.COM "}); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("duplicate update = %v, want ErrEmailTaken", err)
	}
	found, err := repo.FindByEmail("  A@EXAMPLE.COM\n")
	if err != nil || found.ID != owner.ID || found.PasswordHash != "one" {
		t.Fatalf("original account lookup = %+v, %v", found, err)
	}
	if err := repo.Update(other.ID, &model.User{Email: " B2@example.com "}); err != nil {
		t.Fatal(err)
	}
	updated, err := repo.FindByEmail("b2@example.com")
	if err != nil || updated.ID != other.ID || updated.Email != "b2@example.com" || updated.PasswordHash != "two" {
		t.Fatalf("profile-only update = %+v, %v", updated, err)
	}
}

func TestUserRepo_ConcurrentCreateSameEmail(t *testing.T) {
	db := setupUserTestDB(t)
	defer db.Close()
	repo := NewUserRepo(db)
	start := make(chan struct{})
	results := make(chan error)
	for _, email := range []string{"a@example.com", " A@EXAMPLE.COM "} {
		go func() {
			<-start
			results <- repo.Create(&model.User{Email: email, PasswordHash: "hash"})
		}()
	}
	close(start)
	first, second := <-results, <-results
	if !((first == nil && errors.Is(second, ErrEmailTaken)) || (second == nil && errors.Is(first, ErrEmailTaken))) {
		t.Fatalf("concurrent creates = %v, %v; want one success and one ErrEmailTaken", first, second)
	}
}
