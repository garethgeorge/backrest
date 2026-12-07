//go:build windows

package main

import "context"

func onReloadSignal(ctx context.Context, callback func()) {}
