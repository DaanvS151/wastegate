package app

import (
	"context"
	"encoding/binary"
	"fmt"

	"github.com/DaanvS151/wastegate/internal/parquet"
)

// previewParquet reads a Parquet file's footer: two ranged reads, however big
// the file.
func previewParquet(ctx context.Context, c *blobClient, cont, name string, p *preview) error {
	if p.Size < 12 {
		p.Kind, p.Note = "none", "Too small to be a Parquet file."
		return nil
	}
	tail, _, _, err := c.rangeRead(ctx, cont, name, p.Size-8, 8)
	if err != nil {
		return err
	}
	p.ReadBytes += 8
	if string(tail[4:]) != "PAR1" {
		p.Kind, p.Note = "none", "This doesn't end like a Parquet file (no PAR1 marker)."
		return nil
	}
	flen := int64(binary.LittleEndian.Uint32(tail[:4]))
	if flen <= 0 || flen > parquet.MaxFooter || flen > p.Size-12 {
		p.Kind, p.Note = "none", fmt.Sprintf("The Parquet footer says it is %d bytes, which can't be right.", flen)
		return nil
	}
	foot, _, _, err := c.rangeRead(ctx, cont, name, p.Size-8-flen, flen)
	if err != nil {
		return err
	}
	p.ReadBytes += int64(len(foot))
	info, err := parquet.ParseInfo(foot)
	if err != nil {
		p.Kind, p.Note = "none", "The Parquet metadata couldn't be read: "+err.Error()
		return nil
	}
	info.Footer = flen
	p.Kind, p.Parquet = "parquet", info
	return nil
}
