// Command epubclean checks EPUB books for risky content and rebuilds them
// from the parts that are known to be safe.
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"golang.org/x/term"
)

var version = "0.1.2"

const usage = `usage: epubclean [options] <path>...
       epubclean --undo [run]

Checks EPUB books for risky content and rebuilds each one from the parts
that are known to be safe. Originals are backed up under ~/.epubclean.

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

  -h, --help
      --version

Exit codes: 0 nothing to remove, 1 content removed, 2 a file needs your
attention, 3 the tool failed.
`

const (
	exitClean = iota
	exitFindings
	exitAttention
	exitFailure
)

type config struct {
	paths       []string
	out         string
	dry, yes    bool
	interactive bool
	noWeb       bool
	undo        bool
	undoRun     string
}

type usageError string

func (e usageError) Error() string { return string(e) }

func parseArgs(args []string) (*config, error) {
	c := &config{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			c.paths = append(c.paths, args[i+1:]...)
			i = len(args)
		case a == "-o" || a == "--out":
			if i+1 >= len(args) {
				return nil, usageError(a + " needs a directory")
			}
			i++
			c.out = args[i]
		case strings.HasPrefix(a, "--out="):
			c.out = strings.TrimPrefix(a, "--out=")
		case a == "-n" || a == "--dry-run":
			c.dry = true
		case a == "-y" || a == "--yes":
			c.yes = true
		case a == "-i" || a == "--interactive":
			c.interactive = true
		case a == "--no-web-links":
			c.noWeb = true
		case a == "--undo":
			c.undo = true
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				c.undoRun = args[i]
			}
		case strings.HasPrefix(a, "--undo="):
			c.undo, c.undoRun = true, strings.TrimPrefix(a, "--undo=")
		case a == "-h" || a == "--help":
			return nil, usageError("help")
		case a == "--version":
			return nil, usageError("version")
		case len(a) > 2 && a[0] == '-' && a[1] != '-':
			// Combined short flags such as -ny.
			for _, ch := range a[1:] {
				switch ch {
				case 'n':
					c.dry = true
				case 'y':
					c.yes = true
				case 'i':
					c.interactive = true
				default:
					return nil, usageError("unknown option " + a)
				}
			}
		case strings.HasPrefix(a, "-") && a != "-":
			return nil, usageError("unknown option " + a)
		default:
			c.paths = append(c.paths, a)
		}
	}
	switch {
	case c.undo && (len(c.paths) > 0 || c.out != "" || c.interactive || c.noWeb):
		return nil, usageError("--undo takes only an optional run name, --yes and --dry-run")
	case !c.undo && len(c.paths) == 0:
		return nil, usageError("no input paths")
	case c.interactive && c.yes:
		return nil, usageError("--interactive and --yes cannot be combined")
	case c.out == "" && strings.Contains(strings.Join(args, " "), "--out="):
		return nil, usageError("--out needs a directory")
	}
	return c, nil
}

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }

func isTerminal(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

func run(args []string, stdin *os.File, stdout, stderr io.Writer) int {
	cfg, err := parseArgs(args)
	if err != nil {
		switch err.Error() {
		case "help":
			fmt.Fprint(stdout, usage)
			return exitClean
		case "version":
			fmt.Fprintln(stdout, "epubclean "+version)
			return exitClean
		}
		fmt.Fprintf(stderr, "epubclean: %v\n\n%s", err, usage)
		return exitFailure
	}
	if !cfg.dry && !cfg.yes && !isTerminal(stdin) {
		fmt.Fprintln(stderr, "epubclean: no terminal to confirm on; use --yes to go ahead or --dry-run to look first")
		return exitFailure
	}
	st, err := openStore()
	if err != nil {
		fmt.Fprintf(stderr, "epubclean: %v\n", err)
		return exitFailure
	}
	a := &app{cfg: cfg, st: st, in: bufio.NewReader(stdin), out: stdout, err: stderr}
	if cfg.undo {
		return a.undo()
	}
	return a.clean()
}

type app struct {
	cfg *config
	st  *store
	in  *bufio.Reader
	out io.Writer
	err io.Writer
}

const (
	statSkipped = "skipped"
	statNotBook = "not a book"
	statError   = "error"
)

// item is one file found in the inputs.
type item struct {
	path    string // absolute
	display string
	target  string // where the cleaned book is written
	mode    fs.FileMode
	sha     string
	status  string // a verdict, or one of the stat* values
	detail  string
	res     *Result
	opt     Options
	action  string // "", "clean", "move"
	named   bool   // given on the command line, not found in a directory
}

func (a *app) printf(format string, args ...any) { fmt.Fprintf(a.out, format, args...) }

// ask prints a prompt and returns the first letter of the answer.
func (a *app) ask(prompt string) byte {
	a.printf("%s", prompt)
	line, err := a.in.ReadString('\n')
	line = strings.ToLower(strings.TrimSpace(line))
	if err != nil && line == "" {
		a.printf("\n")
		return 'q'
	}
	if line == "" {
		return '\n'
	}
	return line[0]
}

// collect expands the input paths into files.
func (a *app) collect() ([]*item, []string, error) {
	var items []*item
	var notes []string
	seen := map[string]bool{}
	outAbs := ""
	if a.cfg.out != "" {
		outAbs, _ = filepath.Abs(a.cfg.out)
	}
	inside := func(p, dir string) bool {
		return dir != "" && (p == dir || strings.HasPrefix(p, dir+string(filepath.Separator)))
	}
	add := func(abs, display, rel string, info fs.FileInfo, named bool) {
		if seen[abs] {
			return
		}
		seen[abs] = true
		it := &item{path: abs, display: safeText(display), mode: info.Mode().Perm(), target: abs, named: named}
		if outAbs != "" {
			it.target = filepath.Join(outAbs, rel)
		}
		items = append(items, it)
	}
	for _, p := range a.cfg.paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, nil, err
		}
		info, err := os.Lstat(abs)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", p, errors.Unwrap(err))
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			notes = append(notes, safeText(p)+": symbolic link, not followed")
		case info.IsDir():
			root := filepath.Base(abs)
			err := filepath.WalkDir(abs, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					notes = append(notes, safeText(path)+": cannot be read")
					if d != nil && d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				if d.IsDir() {
					if inside(path, outAbs) || inside(path, a.st.home) {
						return filepath.SkipDir
					}
					return nil
				}
				rel, _ := filepath.Rel(abs, path)
				display := filepath.Join(p, rel)
				switch {
				case d.Type()&os.ModeSymlink != 0:
					notes = append(notes, safeText(display)+": symbolic link, not followed")
				case d.Type().IsRegular():
					if strings.HasPrefix(d.Name(), ".epubclean-") && strings.HasSuffix(d.Name(), ".tmp") {
						return nil
					}
					if fi, err := d.Info(); err == nil {
						add(path, display, filepath.Join(root, rel), fi, false)
					}
				}
				return nil
			})
			if err != nil {
				return nil, nil, err
			}
		case info.Mode().IsRegular():
			add(abs, p, filepath.Base(abs), info, true)
		default:
			notes = append(notes, safeText(p)+": not a regular file")
		}
	}
	return items, notes, nil
}

// looksLikeEPUB reports whether a file is an EPUB by its content, or is at
// least a ZIP archive that calls itself one. what names the content if not.
func looksLikeEPUB(path string) (ok bool, what string) {
	info, err := os.Stat(path)
	if err != nil {
		return false, "cannot be read"
	}
	if info.Size() > maxArchiveOnDisk {
		return false, "larger than any book this tool handles"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, "cannot be read"
	}
	entries, _, isZip := checkZip(data)
	named := strings.EqualFold(filepath.Ext(path), ".epub")
	for _, e := range entries {
		if e.Name == "mimetype" || e.Name == "META-INF/container.xml" {
			named = true
		}
	}
	if isZip && named {
		return true, ""
	}
	return false, describeLoose(data)
}

// selectInputs keeps the files the tool supports. Inside a directory,
// anything that is not an EPUB is passed over without comment, except a
// file that claims to be one by its name. A file named on the command line
// must be an EPUB; otherwise it is returned in refused.
func selectInputs(items []*item) (kept []*item, refused []string) {
	for _, it := range items {
		switch {
		case it.named:
			if ok, what := looksLikeEPUB(it.path); !ok {
				refused = append(refused, fmt.Sprintf("%s is not an EPUB (%s)", it.display, what))
				continue
			}
		case strings.EqualFold(filepath.Ext(it.path), ".epub"):
		default:
			// Cheap look first, so large unrelated files are not read whole.
			var head [4]byte
			f, err := os.Open(it.path)
			if err != nil {
				continue
			}
			_, err = io.ReadFull(f, head[:])
			f.Close()
			if err != nil || string(head[:]) != "PK\x03\x04" {
				continue
			}
			if ok, _ := looksLikeEPUB(it.path); !ok {
				continue
			}
		}
		kept = append(kept, it)
	}
	return kept, refused
}

// examine reads one file and decides what it is and what to do with it.
func (a *app) examine(it *item) {
	info, err := os.Stat(it.path)
	if err != nil {
		it.status, it.detail = statError, "cannot be read"
		return
	}
	if info.Size() > maxArchiveOnDisk {
		it.status, it.detail = statNotBook, "larger than any book this tool handles"
		return
	}
	data, err := os.ReadFile(it.path)
	if err != nil {
		it.status, it.detail = statError, "cannot be read"
		return
	}
	it.sha = sha256hex(data)
	entries, problems, isZip := checkZip(data)
	looksEPUB := strings.EqualFold(filepath.Ext(it.path), ".epub")
	for _, e := range entries {
		if e.Name == "mimetype" || e.Name == "META-INF/container.xml" {
			looksEPUB = true
		}
	}
	if !isZip || !looksEPUB {
		it.status, it.detail = statNotBook, describeLoose(data)
		if isZip && len(problems) > 0 {
			it.detail += ", malformed"
		}
		return
	}
	if a.st.known(it.sha) {
		it.status, it.detail = statSkipped, "already cleaned"
		return
	}
	it.res = Clean(data, it.opt)
	it.status = it.res.Verdict
}

func (a *app) scan(items []*item, each func(*item)) {
	workers := min(runtime.NumCPU(), 4)
	type job struct {
		it   *item
		done chan struct{}
	}
	jobs := make(chan job, len(items))
	order := make([]job, len(items))
	for i, it := range items {
		order[i] = job{it, make(chan struct{})}
		jobs <- order[i]
	}
	close(jobs)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				func() {
					defer close(j.done)
					defer func() {
						if r := recover(); r != nil {
							j.it.status, j.it.detail = statError, "the tool failed on this file"
						}
					}()
					a.examine(j.it)
				}()
			}
		}()
	}
	for _, j := range order {
		<-j.done
		each(j.it)
	}
	wg.Wait()
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// report prints the findings of one file.
func (a *app) report(it *item, full bool) {
	label := it.status
	if it.status == verdictCleaned {
		switch {
		case a.cfg.dry:
			label = "would clean"
		case !it.res.HasFindings():
			label = "cleaned, nothing to remove"
		}
		if a.cfg.dry && !it.res.HasFindings() {
			label = "would clean, nothing to remove"
		}
	}
	if it.detail != "" {
		label += " (" + it.detail + ")"
	}
	pad := 50 - len([]rune(it.display))
	if pad < 2 {
		pad = 2
	}
	a.printf("%s%s%s\n", it.display, strings.Repeat(" ", pad), label)
	r := it.res
	if r == nil {
		return
	}
	for _, reason := range r.Reasons {
		a.printf("  reason   %s\n", safeText(reason))
	}
	width := 0
	for _, e := range r.Events {
		width = max(width, len([]rune(clip(e.Path))))
	}
	width = min(width, 44)
	for _, e := range r.Events {
		tag := ""
		if e.Sev == sevHigh {
			tag = "  [high]"
		}
		a.printf("  %-8s %-*s  %s%s\n", e.Verb, width, clip(e.Path), safeText(e.Msg), tag)
	}
	for _, c := range r.Counts {
		tag := ""
		if c.Sev == sevHigh {
			tag = "  [high]"
		}
		a.printf("  removed  %d × %s%s\n", c.N, safeText(c.Key), tag)
		if full {
			for _, s := range c.Samples {
				a.printf("             %s\n", safeText(s))
			}
		}
	}
	if len(r.Web) > 0 {
		hosts := make([]string, 0, len(r.Web))
		total := 0
		for h, n := range r.Web {
			hosts = append(hosts, h)
			total += n
		}
		sort.Slice(hosts, func(i, j int) bool {
			if r.Web[hosts[i]] != r.Web[hosts[j]] {
				return r.Web[hosts[i]] > r.Web[hosts[j]]
			}
			return hosts[i] < hosts[j]
		})
		more := ""
		if !full && len(hosts) > 6 {
			more = fmt.Sprintf(" (+%d more)", len(hosts)-6)
			hosts = hosts[:6]
		}
		for i := range hosts {
			hosts[i] = clip(hosts[i])
		}
		a.printf("  links    %s kept: %s%s\n", plural(total, "web link", "web links"), strings.Join(hosts, ", "), more)
	}
	if full || it.status != verdictCleaned || r.HasFindings() {
		for _, n := range r.Notes {
			a.printf("  note     %s\n", safeText(n))
			if full {
				for _, smp := range r.NoteSamples[n] {
					a.printf("             %s\n", safeText(smp))
				}
			}
		}
	}
}

func (a *app) clean() int {
	items, notes, err := a.collect()
	if err != nil {
		fmt.Fprintf(a.err, "epubclean: %v\n", err)
		return exitFailure
	}
	items, refused := selectInputs(items)
	if len(refused) > 0 {
		for _, r := range refused {
			fmt.Fprintf(a.err, "epubclean: %s\n", r)
		}
		fmt.Fprintln(a.err, "epubclean: only EPUB files are supported; nothing was done")
		return exitFailure
	}
	if a.cfg.out != "" {
		// Two inputs must never land on the same output file.
		targets := map[string]string{}
		for _, it := range items {
			if other, dup := targets[it.target]; dup {
				fmt.Fprintf(a.err, "epubclean: %s and %s would both be written to %s; nothing was written\n",
					safeText(other), it.display, safeText(it.target))
				return exitFailure
			}
			targets[it.target] = it.display
		}
	}
	for _, it := range items {
		it.opt = Options{NoWebLinks: a.cfg.noWeb}
	}
	if a.cfg.interactive {
		a.printf("Checking %s...\n", plural(len(items), "file", "files"))
		a.scan(items, func(*item) {})
	} else {
		a.scan(items, func(it *item) {
			a.report(it, false)
			if it.res != nil && (it.res.HasFindings() || it.status != verdictCleaned) {
				a.printf("\n")
			}
		})
	}
	for _, n := range notes {
		a.printf("%s\n", n)
	}

	count := map[string]int{}
	findings := false
	for _, it := range items {
		count[it.status]++
		if it.status == verdictCleaned {
			it.action = "clean"
			findings = findings || it.res.HasFindings()
			if a.cfg.out != "" {
				if _, err := os.Lstat(it.target); err == nil {
					fmt.Fprintf(a.err, "epubclean: %s already exists; nothing was written\n", safeText(it.target))
					return exitFailure
				}
			}
		}
	}
	a.printf("\n%s checked: %d to clean, %d already cleaned, %d left untouched, %d quarantined, %d not books",
		plural(len(items), "file", "files"), count[verdictCleaned], count[statSkipped], count[verdictUntouched],
		count[verdictQuarantined], count[statNotBook])
	if count[statError] > 0 {
		a.printf(", %d failed", count[statError])
	}
	a.printf("\n")

	code := exitClean
	if findings {
		code = exitFindings
	}
	if count[verdictUntouched]+count[verdictQuarantined]+count[statNotBook] > 0 || len(notes) > 0 {
		code = exitAttention
	}
	if count[statError] > 0 {
		code = exitFailure
	}

	if a.cfg.interactive {
		if !a.review(items) {
			a.printf("Nothing was written.\n")
			return code
		}
	}
	nClean, nMove := 0, 0
	for _, it := range items {
		switch it.action {
		case "clean":
			nClean++
		case "move":
			nMove++
		}
	}
	if nClean+nMove == 0 {
		return code
	}
	where := "overwritten in place; originals are backed up under " + filepath.Join(a.st.home, "backups")
	if a.cfg.out != "" {
		where = "written to " + a.cfg.out + "; originals stay as they are"
	}
	if a.cfg.dry {
		a.printf("Dry run: %s would be %s.\n", plural(nClean, "book", "books"), where)
		if nMove > 0 {
			a.printf("Dry run: %s would be moved to %s.\n", plural(nMove, "file", "files"), filepath.Join(a.st.home, "quarantine"))
		}
		a.printf("Nothing was written.\n")
		return code
	}
	if !a.cfg.yes {
		a.printf("%s will be %s.\n", plural(nClean, "book", "books"), where)
		if nMove > 0 {
			a.printf("%s will be moved to %s.\n", plural(nMove, "file", "files"), filepath.Join(a.st.home, "quarantine"))
		}
		if a.ask("Go ahead? [y/N] ") != 'y' {
			a.printf("Nothing was written.\n")
			return code
		}
	}
	if failed := a.apply(items); failed > 0 {
		return exitFailure
	}
	return code
}

// apply writes the planned changes. Each book is replaced with one rename,
// after its backup has been written and checked, so an interruption leaves
// either the old file or the new one.
func (a *app) apply(items []*item) (failed int) {
	var man *runManifest
	fail := func(it *item, err error) {
		failed++
		fmt.Fprintf(a.err, "epubclean: %s: %v; the original is untouched\n", it.display, err)
	}
	done := 0
	for _, it := range items {
		switch it.action {
		case "move":
			if man == nil {
				if err := a.st.ensure(); err != nil {
					fail(it, err)
					continue
				}
			}
			dst := filepath.Join(a.st.home, "quarantine", it.path)
			if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
				fail(it, err)
				continue
			}
			if _, err := os.Lstat(dst); err == nil {
				dst += "." + it.sha[:8]
			}
			if err := os.Rename(it.path, dst); err != nil {
				fail(it, errors.New("cannot be moved to quarantine"))
				continue
			}
			a.printf("moved    %s -> %s\n", it.display, safeText(dst))
		case "clean":
			// The file must still be the one that was checked.
			if cur, err := fileSHA(it.path); err != nil || cur != it.sha {
				fail(it, errors.New("the file changed while the run was in progress"))
				continue
			}
			newSHA := sha256hex(it.res.Output)
			if a.cfg.out != "" {
				if err := placeCopy(it.target, it.res.Output, 0o755, 0o644); err != nil {
					fail(it, err)
					continue
				}
			} else {
				tmp, err := writeVerified(it.path, it.res.Output, it.mode)
				if err != nil {
					fail(it, err)
					continue
				}
				if man == nil {
					run, err := a.st.newRun()
					if err != nil {
						os.Remove(tmp)
						fail(it, err)
						continue
					}
					man = &runManifest{Run: run}
				}
				backup := filepath.Join(a.st.runDir(man.Run), it.path) + ".orig"
				orig, err := os.ReadFile(it.path)
				if err == nil && sha256hex(orig) != it.sha {
					err = errors.New("the file changed while the run was in progress")
				}
				if err == nil {
					err = placeCopy(backup, orig, 0o700, 0o600)
				}
				if err == nil {
					man.Items = append(man.Items, runItem{Path: it.path, Backup: backup, OrigSHA: it.sha, NewSHA: newSHA})
					err = a.st.saveManifest(man)
				}
				if err != nil {
					os.Remove(tmp)
					fail(it, err)
					continue
				}
				if err := os.Rename(tmp, it.path); err != nil {
					os.Remove(tmp)
					fail(it, err)
					continue
				}
			}
			a.st.remember(newSHA, it.target)
			if err := a.st.saveLedger(); err != nil {
				fmt.Fprintf(a.err, "epubclean: the ledger could not be saved: %v\n", err)
				failed++
			}
			done++
		}
	}
	if done > 0 {
		a.printf("%s written.", plural(done, "book", "books"))
		if man != nil {
			a.printf(" To put the originals back: epubclean --undo %s", man.Run)
		}
		a.printf("\n")
	}
	return failed
}

// review walks through the books one by one. It returns false on quit.
func (a *app) review(items []*item) bool {
	var quiet []*item
	all := false
	for _, it := range items {
		switch it.status {
		case verdictCleaned:
			if !it.res.HasFindings() {
				quiet = append(quiet, it)
				continue
			}
			if all {
				continue
			}
			a.printf("\n")
			a.report(it, false)
		prompt:
			for {
				fonts, links := "rebuilt", "kept"
				if it.opt.DropFonts {
					fonts = "removed"
				}
				if it.opt.NoWebLinks {
					links = "plain text"
				}
				key := a.ask(fmt.Sprintf("(c)lean (s)kip (d)etails (f)onts: %s (l)inks: %s (a)ll remaining (q)uit > ", fonts, links))
				switch key {
				case 'c', '\n':
					break prompt
				case 's':
					it.action = ""
					break prompt
				case 'd':
					a.report(it, true)
				case 'f', 'l':
					data, err := os.ReadFile(it.path)
					if err != nil || sha256hex(data) != it.sha {
						a.printf("The file changed on disk; skipping it.\n")
						it.action = ""
						break prompt
					}
					a.retoggle(it, data, key)
				case 'a':
					all = true
					break prompt
				case 'q':
					return false
				}
			}
		case verdictQuarantined, verdictUntouched, statNotBook, statError:
			if all {
				continue
			}
			a.printf("\n")
			a.report(it, true)
			if it.status == verdictUntouched || it.status == statError {
				continue // a real book that could not be cleaned stays where it is
			}
			switch a.ask(fmt.Sprintf("(l)eave where it is, (m)ove to %s, (q)uit > ", filepath.Join(a.st.home, "quarantine"))) {
			case 'm':
				it.action = "move"
			case 'q':
				return false
			}
		}
	}
	if len(quiet) > 0 && !all {
		a.printf("\n%s had nothing to remove. They would still be rebuilt, which drops metadata and anything hidden.\n",
			plural(len(quiet), "book", "books"))
		switch a.ask("(c)lean them (s)kip them (q)uit > ") {
		case 's':
			for _, it := range quiet {
				it.action = ""
			}
		case 'q':
			return false
		}
	}
	return true
}

// retoggle flips one policy switch for a single book and cleans it again.
func (a *app) retoggle(it *item, data []byte, key byte) {
	opt := it.opt
	if key == 'f' {
		opt.DropFonts = !opt.DropFonts
	} else {
		opt.NoWebLinks = !opt.NoWebLinks
	}
	res := Clean(data, opt)
	if res.Verdict != verdictCleaned {
		a.printf("With that setting the book cannot be cleaned (%s); keeping the previous setting.\n",
			safeText(strings.Join(res.Reasons, "; ")))
		return
	}
	it.opt, it.res = opt, res
	a.report(it, false)
}

func (a *app) undo() int {
	runs := a.st.runs()
	var man *runManifest
	if a.cfg.undoRun != "" {
		if a.cfg.undoRun != filepath.Base(a.cfg.undoRun) {
			fmt.Fprintln(a.err, "epubclean: a run is named by its timestamp, for example 20260101-120000")
			return exitFailure
		}
		m, err := a.st.loadManifest(a.cfg.undoRun)
		if err != nil {
			fmt.Fprintf(a.err, "epubclean: no run named %s\n", safeText(a.cfg.undoRun))
			return exitFailure
		}
		man = m
	} else {
		for i := len(runs) - 1; i >= 0 && man == nil; i-- {
			if m, err := a.st.loadManifest(runs[i]); err == nil && !m.Undone && len(m.Items) > 0 {
				man = m
			}
		}
		if man == nil {
			fmt.Fprintln(a.err, "epubclean: there is no run to undo")
			return exitFailure
		}
	}
	if man.Undone {
		fmt.Fprintf(a.err, "epubclean: run %s was already undone\n", man.Run)
		return exitFailure
	}
	a.printf("Run %s overwrote %s:\n", man.Run, plural(len(man.Items), "book", "books"))
	for _, it := range man.Items {
		a.printf("  %s\n", safeText(it.Path))
	}
	if a.cfg.dry {
		a.printf("Dry run: the originals would be put back. Nothing was written.\n")
		return exitClean
	}
	if !a.cfg.yes && a.ask("Put the originals back? [y/N] ") != 'y' {
		a.printf("Nothing was written.\n")
		return exitClean
	}
	failed, restored := 0, 0
	for _, it := range man.Items {
		problem := func(msg string) {
			failed++
			fmt.Fprintf(a.err, "epubclean: %s: %s\n", safeText(it.Path), msg)
		}
		orig, err := os.ReadFile(it.Backup)
		if err != nil || sha256hex(orig) != it.OrigSHA {
			problem("the backup is missing or damaged; left as it is")
			continue
		}
		cur, err := fileSHA(it.Path)
		switch {
		case err == nil && cur == it.OrigSHA:
			delete(a.st.ledger.Cleaned, it.NewSHA)
			restored++
			continue
		case err == nil && cur != it.NewSHA:
			problem("changed since it was cleaned; left as it is (the original is at " + safeText(it.Backup) + ")")
			continue
		case err != nil && !errors.Is(err, os.ErrNotExist):
			problem("cannot be read")
			continue
		}
		mode := os.FileMode(0o644)
		if fi, err := os.Stat(it.Path); err == nil {
			mode = fi.Mode().Perm()
		}
		if err := placeCopy(it.Path, orig, 0o755, mode); err != nil {
			problem("could not be restored: " + err.Error())
			continue
		}
		delete(a.st.ledger.Cleaned, it.NewSHA)
		restored++
	}
	if err := a.st.saveLedger(); err != nil {
		fmt.Fprintf(a.err, "epubclean: the ledger could not be saved: %v\n", err)
		failed++
	}
	if failed == 0 {
		man.Undone = true
		if err := a.st.saveManifest(man); err != nil {
			failed++
		}
	}
	a.printf("%s restored. The backups stay in %s.\n", plural(restored, "original", "originals"), a.st.runDir(man.Run))
	if failed > 0 {
		return exitFailure
	}
	return exitClean
}
