//go:build bodysave_checked

package main

import (
	"errors"
	"fmt"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// save is the text a blocks write stores: internal/api saves through
// mdblocks.Save, and the store normalises what it is given.
func save(blocks []model.EditorBlock, subject string) ([]byte, error) {
	md, err := mdblocks.Save(subject, blocks)
	if refused := (*model.BlockRefusal)(nil); errors.As(err, &refused) {
		return nil, fmt.Errorf("%s: %w", refused.Reason, err)
	}
	if err != nil {
		return nil, err
	}
	return mdblocks.Normalize(md), nil
}
