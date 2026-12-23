package test

import (
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// instructions returns what nori skill prints, on a computer where nobody signed in.
func instructions(t *testing.T) string {
	t.Helper()
	r := newComputer(t).nori("", "skill")
	if r.exitCode != 0 {
		t.Fatalf("skill exited with %d: %s", r.exitCode, r.stderr)
	}
	return r.stdout
}

func TestSkillPrintsInstructionsThatAnAIAgentCanInstall(t *testing.T) {
	t.Parallel()
	printed := instructions(t)
	// Tools that keep skills in files find each one by these two lines.
	if want := "---\nname: nori\ndescription: "; !strings.HasPrefix(printed, want) {
		t.Errorf("skill printed %.80q, want it to begin with %q", printed, want)
	}
	if answered := parseJSON(t, newComputer(t).nori("", "skill", "--json").stdout)["instructions"]; answered != printed {
		t.Errorf("in JSON, skill answered %.80q, want what it prints without it: %.80q", answered, printed)
	}
}

var (
	codeBlock   = regexp.MustCompile("(?ms)^ *```sh\n(.*?)\n *```$")
	codeSpan    = regexp.MustCompile("`([^`\n]+)`")
	optionName  = regexp.MustCompile(`^--[a-z][a-z-]*`)
	placeholder = regexp.MustCompile(`^<[^<>]+>`)
)

// mentioned returns the commands of nori in the blocks for a shell of a text, and what it
// has between backquotes, each one in words.
func mentioned(t *testing.T, text string) (commands, spans [][]string) {
	t.Helper()
	for _, block := range codeBlock.FindAllStringSubmatch(text, -1) {
		for line := range strings.Lines(strings.ReplaceAll(block[1], "\\\n", " ")) {
			line = strings.TrimPrefix(strings.TrimSpace(line), "sudo -iu nori ") // that user runs it
			if words := wordsOf(t, line); len(words) > 1 && words[0] == "nori" {
				commands = append(commands, words)
			}
		}
	}
	for _, span := range codeSpan.FindAllStringSubmatch(codeBlock.ReplaceAllString(text, ""), -1) {
		if strings.HasPrefix(span[1], "nori ") || optionName.MatchString(span[1]) {
			spans = append(spans, wordsOf(t, span[1]))
		}
	}
	return commands, spans
}

func TestCommandInsideAListIsMentioned(t *testing.T) {
	t.Parallel()
	commands, _ := mentioned(t, instructions(t))
	for _, want := range []string{
		"nori secret replace blog/SESSION_KEY --generate --yes --json",
		"nori import compose.yaml --project shop --plan <mark> --json",
		"nori app remove blog/web --if-revision $id:$number --yes --json",
	} {
		if !slices.ContainsFunc(commands, func(words []string) bool { return strings.Join(words, " ") == want }) {
			t.Errorf("the commands of the instructions are %q, want %q too", commands, want)
		}
	}
}

// wordsOf splits a command as a shell does, for what the documents have: quotes, and files
// that it reads or writes, which are left out. A placeholder such as <id> is a word.
func wordsOf(t *testing.T, line string) []string {
	t.Helper()
	var words []string
	var word strings.Builder
	begun, quote, isFile := false, rune(0), false
	end := func() {
		if !begun {
			return
		}
		if !isFile {
			words = append(words, word.String())
		}
		word.Reset()
		begun, isFile = false, false
	}
	for i, r := range line {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			word.WriteRune(r)
		case r == '\'' || r == '"':
			quote, begun = r, true
		case r == ' ':
			end()
		case !begun && (r == '>' || r == '<' && !placeholder.MatchString(line[i:])):
			isFile = true
		default:
			word.WriteRune(r)
			begun = true
		}
	}
	if quote != 0 {
		t.Fatalf("a quote of %q does not end", line)
	}
	end()
	return words
}

var listedCommand = regexp.MustCompile(`(?m)^  ([a-z-]+) `)

// helpOfCommands returns the help of a command and of every one below it, by its name, such
// as nori app show.
func helpOfCommands(c *computer, name string) map[string]string {
	c.t.Helper()
	help := c.nori("", append(strings.Fields(name)[1:], "--help")...).stdout
	found := map[string]string{name: help}
	_, listed, _ := strings.Cut(help, "Available Commands:\n")
	listed, _, _ = strings.Cut(listed, "\n\n")
	for _, command := range listedCommand.FindAllStringSubmatch(listed, -1) {
		if command[1] != "help" { // it shows the help of the others
			maps.Copy(found, helpOfCommands(c, name+" "+command[1]))
		}
	}
	return found
}

// hasOption reports whether the help of a command has an option.
func hasOption(help, option string) bool {
	return strings.Contains(help, " "+option+" ") || strings.Contains(help, " "+option+"[")
}

// kept is what the shell has in the variables of the documents, which keep what someone read.
var kept = strings.NewReplacer("$id", "abcdefgh2345", "$number", "4")

// checkMentioned checks that nori has each command and each option that a text mentions.
func checkMentioned(t *testing.T, text string) {
	t.Helper()
	text = kept.Replace(text)
	stranger := newComputer(t)
	help := helpOfCommands(stranger, "nori")
	commands, spans := mentioned(t, text)
	if len(commands) == 0 {
		t.Fatal("the text has no command of nori")
	}
	for _, span := range spans {
		first := slices.IndexFunc(span, optionName.MatchString)
		if first < 0 {
			first = len(span)
		}
		if first == 0 { // some command has it
			option := optionName.FindString(span[0])
			if !slices.ContainsFunc(slices.Collect(maps.Values(help)), func(help string) bool { return hasOption(help, option) }) {
				t.Errorf("no command has the option %s", option)
			}
			continue
		}
		called, exists := help[strings.Join(span[:first], " ")]
		if !exists { // it has arguments
			commands = append(commands, span)
			continue
		}
		for _, word := range span[first:] {
			if option := optionName.FindString(word); option != "" && !hasOption(called, option) {
				t.Errorf("%s has no option %s", strings.Join(span[:first], " "), option)
			}
		}
	}
	for _, command := range commands {
		checkTaken(stranger, command[1:])
	}
}

// needNoSession are the commands that do something without one. Here they only show their help.
var needNoSession = []string{"login", "skill", "server", "agent", "doctor"}

// checkTaken checks that nori takes a command as it is written. On a computer without a
// session, nori says that nobody signed in only once it took the whole command.
func checkTaken(c *computer, args []string) {
	c.t.Helper()
	if slices.Contains(needNoSession, args[0]) {
		if r := c.nori("", append(slices.Clone(args), "--help")...); r.exitCode != 0 {
			c.t.Errorf("nori %s exited with %d: %s", strings.Join(args, " "), r.exitCode, r.stderr)
		}
		return
	}
	end := slices.Index(args, "--") // what follows is for an app
	if end < 0 {
		end = len(args)
	}
	r := c.nori("", slices.Insert(slices.Clone(args), end, "--json")...)
	if got, want := parseFailure(c.t, r.stderr), "not-signed-in"; got.Code != want {
		c.t.Errorf("nori %s has the code %q, want %q: %s", strings.Join(args, " "), got.Code, want, got.Error)
	}
}

func TestEveryCommandAndOptionOfTheInstructionsExists(t *testing.T) {
	t.Parallel()
	checkMentioned(t, instructions(t))
}

func TestInstructionsAskForJSONInEachCommand(t *testing.T) {
	t.Parallel()
	commands, _ := mentioned(t, instructions(t))
	for _, words := range commands {
		if !slices.Contains(words, "--json") {
			t.Errorf("the instructions have %q, want it with --json", words)
		}
	}
}

func TestEveryCommandAndOptionOfTheDocumentsExists(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"docs/guide.md"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			text, err := os.ReadFile("../" + name)
			if err != nil {
				t.Fatal(err)
			}
			checkMentioned(t, string(text))
		})
	}
}

// The codes and the exit codes are the ones of the table of errors of the specification.
func TestInstructionsSayWhatToDoForEachError(t *testing.T) {
	t.Parallel()
	advice := map[string][]string{} // the other cells of the row of each code
	for line := range strings.Lines(instructions(t)) {
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		if len(cells) != 3 {
			continue
		}
		for _, code := range codeSpan.FindAllStringSubmatch(cells[0], -1) {
			advice[code[1]] = []string{strings.TrimSpace(cells[1]), strings.TrimSpace(cells[2])}
		}
	}
	for code, exitCode := range map[string]int{
		"undone": 7, "failed": 7, "cancelled": 7, "abandoned": 7,
		"revision-changed": 8, "operation-running": 8, "drift": 8, "plan-changed": 8, "in-use": 8, "app-outdated": 8,
		"machine-offline": 9,
		"unknown":         10, "running": 10, "answer-lost": 10,
		"request-key-reused": 1,
	} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			says, exists := advice[code]
			if !exists {
				t.Fatal("say nothing about it")
			}
			if says[0] != strconv.Itoa(exitCode) {
				t.Errorf("say that %s exits with %s, want %d", code, says[0], exitCode)
			}
			if says[1] == "" {
				t.Errorf("do not say what to do for the code %s", code)
			}
		})
	}
}
