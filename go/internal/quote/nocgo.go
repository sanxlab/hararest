//go:build !cgo

package quote

import (
	"context"
	"errors"
)

// draw needs Cairo, which only a build with cgo can call.
func (s *Service) draw(context.Context, *payload) (*result, error) {
	return nil, errors.New("this build cannot draw quotes: it was made without cgo")
}
