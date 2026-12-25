package webui

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9_]{3,16}$`)
var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-5][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}$`)

type User struct {
	ID        string    `json:"id"`
	Username  string    `json:"username"`
	UUID      string    `json:"uuid"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type userFile struct {
	Users []User `json:"users"`
}

type UserStore struct {
	mu    sync.RWMutex
	path  string
	users []User
}

func LoadUserStore(path string) (*UserStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("users file path is empty")
	}
	store := &UserStore{path: filepath.Clean(path)}
	data, err := os.ReadFile(store.path)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return nil, err
	}
	var file userFile
	if err = json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("decode users file: %w", err)
	}
	for _, user := range file.Users {
		if err = validateUser(user); err != nil {
			return nil, err
		}
	}
	store.users = file.Users
	return store, nil
}

func (s *UserStore) List() []User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	users := make([]User, len(s.users))
	copy(users, s.users)
	return users
}

func (s *UserStore) EnabledNames() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	names := make([]string, 0, len(s.users))
	for _, user := range s.users {
		if user.Enabled {
			names = append(names, user.Username)
		}
	}
	return sortedNames(names)
}

func (s *UserStore) MergeNames(names []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing := make(map[string]struct{}, len(s.users))
	for _, user := range s.users {
		existing[strings.ToLower(user.Username)] = struct{}{}
	}
	changed := false
	for _, name := range names {
		name = strings.TrimSpace(name)
		if !usernamePattern.MatchString(name) {
			continue
		}
		key := strings.ToLower(name)
		if _, ok := existing[key]; ok {
			continue
		}
		now := time.Now().UTC()
		s.users = append(s.users, User{
			ID:        newUUID(),
			Username:  name,
			UUID:      newUUID(),
			Enabled:   true,
			CreatedAt: now,
			UpdatedAt: now,
		})
		existing[key] = struct{}{}
		changed = true
	}
	if !changed {
		return nil
	}
	return s.saveLocked()
}

func (s *UserStore) Create(username string, enabled bool) (User, error) {
	username = strings.TrimSpace(username)
	if !usernamePattern.MatchString(username) {
		return User{}, errors.New("username must contain 3-16 ASCII letters, digits, or underscores")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, user := range s.users {
		if strings.EqualFold(user.Username, username) {
			return User{}, errors.New("username already exists")
		}
	}
	now := time.Now().UTC()
	user := User{
		ID:        newUUID(),
		Username:  username,
		UUID:      newUUID(),
		Enabled:   enabled,
		CreatedAt: now,
		UpdatedAt: now,
	}
	s.users = append(s.users, user)
	if err := s.saveLocked(); err != nil {
		s.users = s.users[:len(s.users)-1]
		return User{}, err
	}
	return user, nil
}

func (s *UserStore) Update(id string, username *string, enabled *bool) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	index := s.findIndexLocked(id)
	if index < 0 {
		return User{}, os.ErrNotExist
	}
	updated := s.users[index]
	if username != nil {
		name := strings.TrimSpace(*username)
		if !usernamePattern.MatchString(name) {
			return User{}, errors.New("username must contain 3-16 ASCII letters, digits, or underscores")
		}
		for i, other := range s.users {
			if i != index && strings.EqualFold(other.Username, name) {
				return User{}, errors.New("username already exists")
			}
		}
		updated.Username = name
	}
	if enabled != nil {
		updated.Enabled = *enabled
	}
	updated.UpdatedAt = time.Now().UTC()
	previous := s.users[index]
	s.users[index] = updated
	if err := s.saveLocked(); err != nil {
		s.users[index] = previous
		return User{}, err
	}
	return updated, nil
}

func (s *UserStore) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	index := s.findIndexLocked(id)
	if index < 0 {
		return os.ErrNotExist
	}
	removed := s.users[index]
	s.users = append(s.users[:index], s.users[index+1:]...)
	if err := s.saveLocked(); err != nil {
		s.users = append(s.users, User{})
		copy(s.users[index+1:], s.users[index:])
		s.users[index] = removed
		return err
	}
	return nil
}

func (s *UserStore) findIndexLocked(id string) int {
	for index, user := range s.users {
		if user.ID == id {
			return index
		}
	}
	return -1
}

func (s *UserStore) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(userFile{Users: s.users}, "", "    ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	temporary, err := os.CreateTemp(filepath.Dir(s.path), ".users-*.tmp")
	if err != nil {
		return err
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	if err = temporary.Chmod(0640); err == nil {
		_, err = temporary.Write(data)
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(temporaryName, s.path); err == nil {
		return nil
	}
	// Windows does not replace an existing file with os.Rename. Keep the
	// temporary-file path for the normal case and fall back to replacement on
	// platforms with that restriction.
	if removeErr := os.Remove(s.path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		return err
	}
	return os.Rename(temporaryName, s.path)
}

func validateUser(user User) error {
	if !uuidPattern.MatchString(user.ID) || !uuidPattern.MatchString(user.UUID) {
		return errors.New("user records require canonical UUID id and uuid")
	}
	if !usernamePattern.MatchString(user.Username) {
		return fmt.Errorf("invalid username in users file: %q", user.Username)
	}
	return nil
}

func newUUID() string {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	value[6] = (value[6] & 0x0f) | 0x40
	value[8] = (value[8] & 0x3f) | 0x80
	const hex = "0123456789abcdef"
	var output [36]byte
	positions := [16]int{0, 2, 4, 6, 9, 11, 14, 16, 19, 21, 24, 26, 28, 30, 32, 34}
	for index, position := range positions {
		output[position] = hex[value[index]>>4]
		output[position+1] = hex[value[index]&0x0f]
	}
	output[8], output[13], output[18], output[23] = '-', '-', '-', '-'
	return string(output[:])
}

func sortedNames(names []string) []string {
	sort.Slice(names, func(i, j int) bool {
		return strings.ToLower(names[i]) < strings.ToLower(names[j])
	})
	return names
}
