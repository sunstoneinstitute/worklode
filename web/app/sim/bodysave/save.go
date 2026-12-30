//go:build !bodysave_checked

package main

import (
	"errors"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// save is the text a blocks write stores in a checkout from before
// mdblocks.Save: written, normalised, and never compared with the blocks.
func save(blocks []model.EditorBlock, _ string) ([]byte, error) {
	if err := checkBlocks(blocks); err != nil {
		return nil, err
	}
	md, err := mdblocks.Write(blocks)
	if err != nil {
		return nil, err
	}
	if len(md) > maxBody {
		return nil, errTooLarge
	}
	return mdblocks.Normalize(md), nil
}

// checkBlocks is what internal/api's blocksMarkdown checked before it wrote.
func checkBlocks(blocks []model.EditorBlock) error {
	for _, b := range blocks {
		if err := b.Validate(); err != nil {
			return err
		}
	}
	return nil
}

var errTooLarge = errors.New("the blocks' Markdown is too large")
