package main

import (
	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// save is the text a blocks write stores.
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
