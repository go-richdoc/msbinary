// Copyright (c) the go-richdoc authors.
// SPDX-License-Identifier: BSD-3-Clause

package msbinary

import (
	"errors"
	"fmt"
	"time"
)

var (
	errPanic = errors.New("the reader panicked")
	errHung  = errors.New("the reader did not answer")
)

// guarded runs one call of the reader on a file that may be hostile. A panic
// and a loop that does not end become errors of their own, so that each test
// states that its file gets an answer, and which one.
func guarded(f func() error) error {
	done := make(chan error, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- fmt.Errorf("%w: %v", errPanic, p)
			}
		}()
		done <- f()
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(30 * time.Second):
		return errHung
	}
}
