// Package userapi is the application that the tour in the README tests.
// It is a small HTTP service for users in SQLite. One endpoint calls the
// upstream verify.example, which checks an email address.
package userapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	_ "modernc.org/sqlite" // The SQLite driver.
)

// Schema is the schema of the database.
const Schema = `
CREATE TABLE users (
	id       INTEGER PRIMARY KEY,
	name     TEXT NOT NULL UNIQUE,
	email    TEXT NOT NULL,
	verified INTEGER NOT NULL DEFAULT 0
);`

// User is a row of the table users, and the body of the responses.
type User struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Email    string `json:"email"`
	Verified bool   `json:"verified"`
}

// NewUser is the body of "POST /users".
type NewUser struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// Open opens the SQLite database at path and creates the schema.
func Open(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	if _, err = db.ExecContext(context.Background(), Schema); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// New returns the handler of the service. The service sends its outbound
// requests with client.
func New(db *sql.DB, client *http.Client) http.Handler {
	s := &service{db: db, client: client}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /users", s.create)
	mux.HandleFunc("GET /users/{id}", s.get)
	mux.HandleFunc("DELETE /users/{id}", s.delete)
	mux.HandleFunc("POST /users/{id}/verify", s.verify)
	return mux
}

type service struct {
	db     *sql.DB
	client *http.Client
}

// create inserts a user. A name that exists gives 409 Conflict.
func (s *service) create(w http.ResponseWriter, r *http.Request) {
	var req NewUser
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}
	var taken bool
	err := s.db.QueryRowContext(r.Context(),
		"SELECT EXISTS (SELECT 1 FROM users WHERE name = ?)", req.Name).Scan(&taken)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if taken {
		http.Error(w, "name is taken", http.StatusConflict)
		return
	}
	res, err := s.db.ExecContext(r.Context(),
		"INSERT INTO users (name, email) VALUES (?, ?)", req.Name, req.Email)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	id, err := res.LastInsertId()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusCreated, User{ID: id, Name: req.Name, Email: req.Email})
}

func (s *service) get(w http.ResponseWriter, r *http.Request) {
	u, ok := s.load(w, r)
	if ok {
		writeJSON(w, http.StatusOK, u)
	}
}

func (s *service) delete(w http.ResponseWriter, r *http.Request) {
	res, err := s.db.ExecContext(r.Context(), "DELETE FROM users WHERE id = ?", r.PathValue("id"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		http.NotFound(w, r)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// verify asks verify.example to check the email address of the user. If the
// upstream fails, the service answers 502 Bad Gateway.
func (s *service) verify(w http.ResponseWriter, r *http.Request) {
	u, ok := s.load(w, r)
	if !ok {
		return
	}
	body, err := json.Marshal(map[string]string{"email": u.Email})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost,
		"https://verify.example/v1/checks", bytes.NewReader(body))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		http.Error(w, "verify.example is unreachable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	var check struct {
		Valid bool `json:"valid"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&check) != nil {
		http.Error(w, fmt.Sprintf("verify.example answered %d", resp.StatusCode), http.StatusBadGateway)
		return
	}
	if !check.Valid {
		http.Error(w, "email is not valid", http.StatusUnprocessableEntity)
		return
	}
	if _, err = s.db.ExecContext(r.Context(),
		"UPDATE users SET verified = 1 WHERE id = ?", u.ID); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	u.Verified = true
	writeJSON(w, http.StatusOK, u)
}

// load reads the user of the path. If there is no such user, it writes
// 404 Not Found and returns false.
func (s *service) load(w http.ResponseWriter, r *http.Request) (User, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return User{}, false
	}
	u := User{ID: id}
	err = s.db.QueryRowContext(r.Context(),
		"SELECT name, email, verified FROM users WHERE id = ?", id).
		Scan(&u.Name, &u.Email, &u.Verified)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		http.NotFound(w, r)
		return User{}, false
	case err != nil:
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return User{}, false
	}
	return u, true
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
