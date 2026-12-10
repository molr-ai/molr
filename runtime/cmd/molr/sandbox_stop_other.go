//go:build !linux

package main

import (
	"context"
	"fmt"
)

func stopManagedContainerNode(context.Context) error {
	return fmt.Errorf("managed container maintenance requires Linux")
}
