/*
Copyright 2022-2026 The CloudTTY Authors.

SPDX-License-Identifier: Apache-2.0

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package workpool

import (
	"reflect"
	"sync"
)

type Interface interface {
	Add(item interface{})
	Len() int
	Get() interface{}
	Remove(item interface{})
	Has(item interface{}) bool
	All() []interface{}
}

type Type struct {
	queue []t
	dirty set

	sync.RWMutex
}

func newQueue() *Type {
	return &Type{dirty: set{}}
}

type (
	empty struct{}
	t     interface{}
	set   map[t]empty
)

func (s set) has(item t) bool {
	_, exists := s[item]
	return exists
}

func (s set) insert(item t) {
	s[item] = empty{}
}

func (s set) delete(item t) {
	delete(s, item)
}

func (q *Type) Add(item interface{}) {
	q.RWMutex.Lock()
	defer q.RWMutex.Unlock()

	if q.dirty.has(item) {
		return
	}

	q.dirty.insert(item)
	q.queue = append(q.queue, item)
}

func (q *Type) Len() int {
	q.RWMutex.RLock()
	defer q.RWMutex.RUnlock()
	return len(q.queue)
}

func (q *Type) Get() interface{} {
	q.RWMutex.Lock()
	defer q.RWMutex.Unlock()

	if len(q.queue) == 0 {
		return nil
	}

	item := q.queue[0]
	q.queue[0] = nil
	q.queue = q.queue[1:]

	q.dirty.delete(item)

	return item
}

func (q *Type) Remove(item interface{}) {
	q.RWMutex.Lock()
	defer q.RWMutex.Unlock()

	if len(q.queue) == 0 {
		return
	}

	if !q.dirty.has(item) {
		return
	}

	for idx, obj := range q.queue {
		if reflect.DeepEqual(obj, item) {
			q.queue = append(q.queue[:idx], q.queue[idx+1:]...)
			break
		}
	}

	q.dirty.delete(item)
}

func (q *Type) Has(item interface{}) bool {
	q.RWMutex.RLock()
	defer q.RWMutex.RUnlock()

	return q.dirty.has(item)
}

func (q *Type) All() []interface{} {
	q.RWMutex.RLock()
	defer q.RWMutex.RUnlock()

	// Must not call q.Len() here: it takes RLock again, and Go's RWMutex is
	// write-preferring, so a concurrent Add() blocked on Lock() would deadlock
	// this goroutine against itself.
	items := make([]interface{}, 0, len(q.queue))
	for _, item := range q.queue {
		items = append(items, item)
	}

	return items
}
