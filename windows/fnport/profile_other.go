//go:build !windows

package main

import "errors"

func profileCrypt([]byte, bool) ([]byte, error) { return nil, errors.New("требуется Windows") }
