// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"errors"
	"path/filepath"
	"sort"
	"sync"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

// StoreOpener returns a Store and an idempotent release function.
type StoreOpener func(string, vmdconfig.VMDConfig) (*Store, func() error, error)

type sharedStore struct {
	store  *Store
	config vmdconfig.VMDConfig
	users  int
}

// SharedStores gives concurrent daemon goroutines one Store and therefore one
// SQLite connection pool for each state directory.
type SharedStores struct {
	// RequestMachineReconcile is configured before the first Open.
	RequestMachineReconcile func(string, vmdconfig.VMDConfig, string)
	mu                      sync.Mutex
	stores                  map[string]*sharedStore
}

func NewSharedStores() *SharedStores {
	return &SharedStores{stores: make(map[string]*sharedStore)}
}

// Open acquires a reference to the state directory's shared Store.
func (s *SharedStores) Open(directory string, config vmdconfig.VMDConfig) (*Store, func() error, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	absolute, err := filepath.Abs(directory)
	if err != nil {
		return nil, nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "shared state directory path is invalid", Fields: []diagnostic.Field{{Label: "received path", Value: directory}}, Cause: err}
	}
	directory = filepath.Clean(absolute)
	if config == (vmdconfig.VMDConfig{}) {
		config = vmdconfig.Default()
	}
	if current := s.stores[directory]; current != nil {
		if current.config.DatabaseLockTimeout != config.DatabaseLockTimeout {
			return nil, nil, &diagnostic.Error{
				Code: diagnostic.CodeConflict, Summary: "state directory is already open with a different database lock timeout",
				Fields: []diagnostic.Field{{Label: "state directory", Value: directory}},
				Hint:   "restart vm-daemon.service so the updated state configuration takes effect",
			}
		}
		current.users++
		return current.store, s.release(directory, current), nil
	}
	store, err := New(directory, config)
	if err != nil {
		return nil, nil, err
	}
	if request := s.RequestMachineReconcile; request != nil {
		store.requestReconcile = func(id string) { request(directory, config, id) }
	}
	current := &sharedStore{store: store, config: config, users: 1}
	s.stores[directory] = current
	return store, s.release(directory, current), nil
}

func (s *SharedStores) release(directory string, expected *sharedStore) func() error {
	var once sync.Once
	var releaseErr error
	return func() error {
		once.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			current := s.stores[directory]
			if current != expected || current.users < 1 {
				releaseErr = &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "shared state database reference is invalid", Fields: []diagnostic.Field{{Label: "state directory", Value: directory}}}
				return
			}
			current.users--
		})
		return releaseErr
	}
}

// Remove closes and evicts one inactive state directory before it is deleted.
func (s *SharedStores) Remove(directory string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	absolute, err := filepath.Abs(directory)
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "shared state directory path is invalid", Fields: []diagnostic.Field{{Label: "received path", Value: directory}}, Cause: err}
	}
	directory = filepath.Clean(absolute)
	current := s.stores[directory]
	if current == nil {
		return nil
	}
	if current.users != 0 {
		return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "state directory is still in use", Fields: []diagnostic.Field{{Label: "state directory", Value: directory}}, Hint: "wait for active operations to finish and retry"}
	}
	delete(s.stores, directory)
	return current.store.Close()
}

// Close releases every inactive Store retained by the daemon.
func (s *SharedStores) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	directories := make([]string, 0, len(s.stores))
	for directory := range s.stores {
		directories = append(directories, directory)
	}
	sort.Strings(directories)
	var cleanup []error
	for _, directory := range directories {
		current := s.stores[directory]
		if current.users != 0 {
			cleanup = append(cleanup, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "shared state database is still in use during shutdown", Fields: []diagnostic.Field{{Label: "state directory", Value: directory}}})
			continue
		}
		delete(s.stores, directory)
		if err := current.store.Close(); err != nil {
			cleanup = append(cleanup, err)
		}
	}
	return errors.Join(cleanup...)
}
