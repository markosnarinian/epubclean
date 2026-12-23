# epubclean

Checks EPUB books for risky content and rebuilds each one from the parts that are known to be safe.

An EPUB is a ZIP archive of web pages. It can carry scripts, tracking images, links that open other apps, fonts with embedded programs, and files that are not what their names claim. `epubclean` does not try to spot and cut out the bad parts. It reads each book, keeps only what is on its list of safe content, and writes a new book from that. Anything it does not recognise is left out and reported.

It makes no network connections and never executes anything from a book.

## Install

```bash
brew tap markosnarinian/epubclean https://github.com/markosnarinian/epubclean
```

```bash
brew install epubclean
```

Or with Go 1.26 or later:

```bash
go install github.com/markosnarinian/epubclean@latest
```

## Use

```text
usage: epubclean [options] <path>...
       epubclean --undo [run]

Arguments:
  <path>...            EPUB files and/or directories (searched recursively
                       for EPUBs; other files in them are ignored)

Output:
  -o, --out <dir>      Write cleaned copies here and leave originals untouched
                       (default: overwrite each book in place)

Run control:
  -n, --dry-run        Run everything in memory, write nothing
  -y, --yes            Skip the confirmation prompt
  -i, --interactive    Review and decide book by book (not with --yes)
      --undo [run]     Put a run's originals back (default: the latest run)

Policy:
      --no-web-links   Turn links to websites into plain text
```

Look first, change nothing:

```bash
epubclean --dry-run ~/Books
```

Clean a library in place. Every book is checked, the findings are printed, and one prompt asks before anything is written:

```bash
epubclean ~/Books
```

Put the originals back:

```bash
epubclean --undo
```

### What the output looks like

```text
Author/Title.epub                                  cleaned
  dropped  extra/myfile.bogusextension   unrecognised content, 48 KB (declared as application/x-whatever)
  dropped  img/cover.dat                 Windows executable declared as image/jpeg  [high]
  fixed    img/fig1.jpg                  PNG declared as jpeg, kept and relabelled
  removed  3 × event handler  [high]
  links    12 web links kept: example.com, example.org

Author/Other.epub                                  left untouched
  reason   1 item(s) in the reading order cannot be cleaned
  blocked  text/part2.xml                part of the reading order cannot be kept
```

| Verdict | Meaning |
| --- | --- |
| cleaned | Rebuilt from safe parts and verified. |
| already cleaned | An earlier run produced this exact file; skipped. |
| left untouched | A readable chapter could not be kept, or verification failed. The file is not modified. |
| quarantined | The archive shows signs of tampering or is encrypted. The file is not modified. |
| not a book | A file named `.epub` that is something else, identified by its content. The file is not modified. |

Only EPUB is supported. Inside a directory, files that are not EPUBs are ignored. A file named directly on the command line must be an EPUB; if one is not, the tool stops with an error before doing anything.

Exit codes: `0` nothing to remove, `1` content was removed, `2` at least one file needs your attention, `3` the tool failed.

## What happens to each kind of content

Nothing is copied byte for byte. Everything kept is read, checked against a whitelist and written out again.

| Content | Treatment |
| --- | --- |
| Chapters (XHTML, HTML) | Rewritten as XHTML with whitelisted elements and attributes. Scripts, event handlers, forms, frames, embedded objects, audio and video elements are removed. |
| Stylesheets | Rewritten from parsed rules. Only known functions survive; `url()` may point only at files inside the book. |
| JPEG, PNG, GIF | Decoded to pixels and encoded again. Metadata, colour profiles and trailing data are gone. GIF animation is kept. |
| WebP, BMP, TIFF | Decoded and written as PNG or JPEG. |
| SVG | Rewritten by whitelist; scripts, animation and foreign content removed. |
| Fonts (TrueType, OpenType, WOFF) | Rebuilt as a new TrueType font from glyph outlines, widths, character map, names, kerning pairs and standard ligatures. Hinting and layout programs do not exist in the result. |
| Table of contents, package file, container | Written fresh. |
| Links inside the book | Kept. |
| Links to websites | Kept and their domains listed, or turned into plain text with `--no-web-links`. |
| Every other link (`javascript:`, `data:`, `file:`, network shares, app schemes, `mailto:`, `tel:`) | Turned into plain text. |
| Anything loaded from the network | Removed. |
| Scripts, audio, video, PDFs, Office files, archives, executables | Dropped. |
| Files not in the book's file list, files whose content does not match their declared type, unrecognised content | Dropped. Two allowed image types mislabelled as each other are kept and relabelled. |
| DRM and signature files, store and app leftovers, Adobe page templates | Dropped. |
| Fonts that cannot be rebuilt, WOFF2, font collections, fonts for scripts that need layout rules (Arabic, Indic and similar) | Dropped along with their `@font-face` rules; the reading app's own fonts are used. |

A file's type is decided from its content, never from its name.

### Archives that are quarantined

Decompression bombs and oversized entries; paths with `../`, absolute paths and symbolic links; duplicate entry names; encrypted entries or encrypted content; data hidden before, after or between the entries; any disagreement between the archive's two file listings.

### Verification

Before a book is written, the rebuilt copy is cleaned a second time and must come through with nothing left to remove. The readable text of every chapter must match the original, and every item in the reading order must have survived. If any check fails the original is left untouched.

## Overwriting, backups and undo

Without `--out`, each book is replaced in place:

1. The rebuilt copy is written to a temporary file beside the original and read back.
2. The original is copied to `~/.epubclean/backups/<run>/<full original path>.orig` and its hash checked.
3. One rename puts the new file in place.

An interruption leaves either the old file or the new one. Backups are always made and never deleted by the tool. `~/.epubclean` is readable by its owner only.

`~/.epubclean/ledger.json` holds the hashes of books the tool has written, so later runs skip them. The record is kept outside the books because a marker inside a file could be forged by whoever made the file.

`epubclean --undo [run]` restores a run's originals and removes those books from the ledger.

## Interactive mode

`epubclean -i <path>...` checks everything first, then asks about each book that has findings:

```text
(c)lean (s)kip (d)etails (f)onts: rebuilt (l)inks: kept (a)ll remaining (q)uit >
```

`d` shows where each finding was, `f` switches between rebuilt fonts and no fonts for that book, `l` switches web links between kept and plain text. Quarantined files and files that are not books can be left where they are or moved to `~/.epubclean/quarantine/`. Nothing is written until one final confirmation.

## Limits

- EPUB only.
- A cleaned book is safer, not guaranteed safe: bugs in a reading app's handling of ordinary text, images and styles are out of reach.
- JPEG images are re-encoded at about their original quality, which costs a little fidelity.
- Rebuilt fonts lose hinting and advanced layout features; text set in Latin, Greek and Cyrillic looks the same at reading sizes.
- Fixed-layout books and books that depended on scripts will lose that behaviour.
- Symbolic links are reported and not followed.
- macOS and Linux.

## Development

```bash
go test ./...
```

The tests build hostile books in memory (zip bomb, path traversal, script in a chapter, remote image, external entity, disguised executable, encrypted entry and more) and check each one ends in the expected verdict.

## Licence

MIT
