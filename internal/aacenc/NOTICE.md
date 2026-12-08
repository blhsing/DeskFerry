# Third-party material in internal/aacenc

`tables_huffman.go` and `tables_swb.go` hold the normative AAC Huffman
codebooks and scalefactor-band tables of ISO/IEC 14496-3. Their transcription
was taken from [arabian9ts/aac-go](https://github.com/arabian9ts/aac-go)
(`internal/tables/`), which is licensed under the Apache License, Version 2.0;
a copy of that license is in `LICENSE-aac-go-tables.txt`.

Changes made here: the tables were reformatted into this package's types and
are checked by `tables_test.go` (every codebook prefix-free and complete) and
by the Media Foundation decoding tests. The rest of `internal/aacenc` is
DeskFerry's own code.
