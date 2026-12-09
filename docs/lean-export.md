# Lean export and the NTFS file table

`gdu --lean -o scan.json C:\` writes a disk usage export that stays small however
many files a drive holds: every folder keeps its totals, but only the files of at
least `--min-file-size` (default 1 MiB) keep an entry of their own. The smaller
files of a folder are lumped into one entry. The tree is built while the scan
runs, never as a full tree of every file, and the JSON is written as the tree is
walked.

On Windows, `--mft auto` (the default) reads the NTFS file table (`$MFT`) straight
from the volume instead of walking the folders, which is several times faster.
This needs administrator rights. When the table cannot be read (no administrator
rights, FAT, exFAT or ReFS, a network drive, or not Windows) gdu walks the folders
instead, without a fuss. `--mft on` fails rather than walk, and `--mft off` always walks.

## Format

The export is gdu's ncdu format, `[1,2,{meta},[{root dir}, entries...]]`, which
`gdu -f` and ncdu read. Additions, all under keys other readers ignore:

- The meta says how the tree was scanned: `"ianitor_source":"mft"` or `"walk"`.
- Every folder carries its totals as gdu writes them (`gdu_asize`, `gdu_dsize`,
  `items`) and the number of files below it, `count`.
- The small files of a folder are one ordinary file entry:

  ```json
  {"name":"<small files>","asize":N,"dsize":N,"ianitor_lump":true,"count":K}
  ```

  `ianitor_lump` marks it; `count` is the number of files it stands for. Windows
  does not allow `<` and `>` in file names, so the name cannot clash with a real
  file there.

## What the file table counts

- `asize` is the size of the file's unnamed data stream; `dsize` the clusters it
  takes: its allocated size, or for a compressed or sparse file (a OneDrive file
  kept online only, for example) what it really occupies. A file small enough to
  live inside its file record takes no clusters (`dsize` 0).
- A file with several hard links is counted once, under its first Win32 name.
- The NTFS metadata files (`$MFT`, `$LogFile`, `$Bitmap`, the `$Extend` folder and
  so on) are left out, as a folder walk never sees them.
- Junctions and folder mount points are empty folders: what they point to is not
  counted again.
- `--ignore-dirs`, `--ignore-dirs-pattern`, `--ignore-from`, `--ignore-from-gitignore`
  and `--no-hidden` work with both scans. The filters that pick files (`--type`,
  `--min-size`, the time filters and the like) are refused with `--lean`.
