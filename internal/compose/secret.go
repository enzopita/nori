package compose

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/enzopita/nori/internal/app"
)

// secret is a secret of the plan while it is being made. The texts that have it point
// to it, so it can get its name at the end.
type secret struct {
	name     string // in the project
	variable string // which gives it that name, unless another secret has it
	value    string
	from     Origin
	why      said
}

// secretFile is a secret that an app has as a file.
type secretFile struct {
	service string
	index   int // in Document.SecretFiles
	use     *secret
}

// secretWords are in the name of a variable that looks like a secret.
var secretWords = []string{"PASSWORD", "PASSWD", "SECRET", "TOKEN", "KEY", "CREDENTIAL"}

const (
	becauseOfName    = "its name looks like the one of a secret"
	becauseOfPerson  = "--secret says so"
	becauseOfUse     = "it gives its whole value to a variable that looks like a secret"
	becauseOfCopy    = "it has the value of another secret in it"
	becauseOfAddress = "it has an address with a password"
	becauseOfFile    = "the Compose file has it as one"
	becauseOfDollar  = "it has a $ right before another one, and an app of Nori can have that only in a secret. To have it as text, change it in the Compose file"
)

func (c *converter) isSecret(service, name, value string) bool {
	return c.whySecret(service, name, value) != ""
}

// whySecret returns why the value that a variable has in a service becomes a secret, if it
// does.
func (c *converter) whySecret(service, name, value string) said {
	upper := strings.ToUpper(name)
	isNamedAsOne := slices.ContainsFunc(secretWords, func(word string) bool { return strings.Contains(upper, word) })
	isPath := isOfFile(name) && slices.Contains(c.filePaths[service], value)
	switch {
	case slices.Contains(c.choices.Secrets, name):
		return becauseOfPerson
	case slices.Contains(c.choices.NotSecrets, name):
		return ""
	case isNamedAsOne && !isPath:
		return becauseOfName
	case c.promoted[name]:
		return becauseOfUse
	default:
		return ""
	}
}

// isOfFile reports whether the name of a variable says that it has the path of a file, as
// POSTGRES_PASSWORD_FILE does.
func isOfFile(name string) bool { return strings.HasSuffix(strings.ToUpper(name), "_FILE") }

// findFiles finds the paths of the files that each service has from configs, secrets and
// volumes. It has to be before anything is a secret, and a path can need a variable, so it
// converts only those, apart from the plan.
func (c *converter) findFiles() {
	apart := newConverter(c.source, c.choices, c.machine)
	apart.file, apart.own, apart.given, apart.origins = c.file, c.own, c.given, c.origins
	for _, name := range c.names {
		apart.services[name] = map[string]any{}
		for _, key := range []string{"configs", "secrets", "volumes"} {
			if value, isThere := c.services[name][key]; isThere {
				apart.services[name][key] = value
			}
		}
		apart.convertService(name)
		document := &apart.apps[name].Document
		for _, file := range document.Files {
			c.filePaths[name] = append(c.filePaths[name], file.Path.Value())
		}
		for _, file := range document.SecretFiles {
			c.filePaths[name] = append(c.filePaths[name], file.Path.Value())
		}
	}
}

// notSecret returns the option that makes a variable be no secret, if one does. While a
// person says --secret, none does.
func (c *converter) notSecret(variable string) []said {
	if slices.Contains(c.choices.Secrets, variable) {
		return nil
	}
	return []said{say("--not-secret %s", written(variable))}
}

// variables returns the ones that a text of a service can use.
func (c *converter) variables(service string) variables {
	isSecret := func(name, value string) bool { return c.isSecret(service, name, value) }
	return variables{given: c.given, own: c.own, secret: isSecret, keep: func(name, value string) *secret {
		from := FromComposeFile
		if given, isGiven := c.given[name]; isGiven && given == value {
			from = c.origins[name]
		}
		return c.keep(name, value, from, c.whySecret(service, name, value))
	}}
}

// keep returns the secret of a variable with a value. The same name with another value
// is another secret.
func (c *converter) keep(variable, value string, from Origin, why said) *secret {
	for _, known := range c.secrets {
		if known.variable == variable && known.value == value {
			return known
		}
	}
	made := &secret{name: variable, variable: variable, value: value, from: from, why: why}
	c.secrets = append(c.secrets, made)
	return made
}

// asSecret makes the whole value of a variable of an app a secret. If only another
// variable gives it, the secret is that one, which others can use too.
func (c *converter) asSecret(variable string, text Text, why said) Text {
	if text.isOneSecret() {
		return text
	}
	from := FromComposeFile
	if only, isOne := text.only(); isOne && only.kind == givenPart {
		from = FromEnvFile
		if origin, isGiven := c.origins[only.name]; isGiven {
			from = origin
			if !slices.Contains(c.choices.NotSecrets, only.name) {
				variable = only.name
			}
		}
	}
	use := c.keep(variable, text.Value(), from, why)
	return Text{[]part{{kind: secretPart, name: variable, value: use.value, use: use}}}
}

func (t Text) only() (part, bool) {
	if len(t.parts) != 1 {
		return part{}, false
	}
	return t.parts[0], true
}

// promote finds the variables that are secrets because of where they are used. In
// POSTGRES_PASSWORD: ${DB_PASS}, the secret is DB_PASS, which an address can have too.
func (c *converter) promote() {
	accepted := map[string]bool{} // variables that would be promoted
	refused := map[string]bool{}  // used where Nori takes no secret
	expander := variables{given: c.given, own: c.own, secret: func(string, string) bool { return false }}
	for _, name := range c.names {
		for key, value := range c.services[name] {
			if key == "environment" {
				variables, _ := environmentOf(value) // and environment stops the import if it is not valid
				for _, variable := range variables {
					text, err := expander.expand(variable.value)
					if err != nil {
						continue
					}
					if only, isOne := text.only(); isOne && only.name != "" && c.isSecret(name, variable.name, text.Value()) {
						accepted[only.name] = true
					}
				}
				continue
			}
			if rule, isKnown := serviceKeys[key]; !isKnown || rule.convert == nil || rule.takesSecrets {
				continue
			}
			for _, text := range textsIn(value) {
				found, err := expander.expand(text)
				if err != nil {
					continue
				}
				for _, p := range found.parts {
					refused[p.name] = true
				}
			}
		}
	}
	for name := range accepted {
		if !refused[name] && !slices.Contains(c.choices.NotSecrets, name) {
			c.promoted[name] = true
		}
	}
}

// textsIn returns every text in a value of a Compose file, without the keys.
func textsIn(value any) []string {
	switch value := value.(type) {
	case string:
		return []string{value}
	case map[string]any:
		var texts []string
		for _, key := range slices.Sorted(maps.Keys(value)) {
			texts = append(texts, textsIn(value[key])...)
		}
		return texts
	case []any:
		var texts []string
		for _, item := range value {
			texts = append(texts, textsIn(item)...)
		}
		return texts
	default:
		return nil
	}
}

// shortestCopy is how long a secret has to be for Nori to look for copies of it. A
// shorter one, such as "admin", is in texts that have nothing to do with it.
const shortestCopy = 8

// addressPassword finds the password of an address, such as postgres://user:password@db.
var addressPassword = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s/:@]*:([^\s/@]+)@`)

// hasAddressPassword reports whether a text has an address with a password that is not
// a secret already.
func (t Text) hasAddressPassword() bool {
	const mark = "\x00"
	var text strings.Builder
	for _, p := range t.parts {
		if p.kind == secretPart {
			text.WriteString(mark)
			continue
		}
		text.WriteString(p.value)
	}
	for _, found := range addressPassword.FindAllStringSubmatch(text.String(), -1) {
		if strings.ReplaceAll(found[1], mark, "") != "" {
			return true
		}
	}
	return false
}

// protectCopies finds the values of secrets in texts that would show them.
func (c *converter) protectCopies() {
	for _, name := range c.names {
		document := &c.apps[name].Document
		for i := range document.Variables {
			v := &document.Variables[i]
			if v.Value.isOneSecret() || c.isAccepted(v) {
				continue
			}
			switch {
			case !c.withoutCopies(v.Value, true).isWritable():
				v.Value = c.asSecret(v.Name, v.Value, becauseOfDollar)
			case v.Value.hasAddressPassword():
				v.Value = c.asSecret(v.Name, v.Value, becauseOfAddress)
			case c.hasCopy(v.Value):
				v.Value = c.asSecret(v.Name, v.Value, becauseOfCopy)
			}
		}
	}
	for _, name := range c.names {
		document := &c.apps[name].Document
		for _, text := range document.withSecrets() {
			*text = c.withoutCopies(*text, true)
		}
		for _, text := range document.withoutSecrets() {
			*text = c.withoutCopies(*text, false)
		}
	}
}

// isAccepted reports whether a person said that the value of a variable is no secret, by
// its name or by the one of the variable that gives it.
func (c *converter) isAccepted(v *Variable) bool {
	only, isOne := v.Value.only()
	return slices.Contains(c.choices.NotSecrets, v.Name) ||
		isOne && only.name != "" && slices.Contains(c.choices.NotSecrets, only.name)
}

// withSecrets returns the texts of a document that can have a secret in them.
func (d *Document) withSecrets() []*Text {
	var texts []*Text
	for i := range d.Variables {
		texts = append(texts, &d.Variables[i].Value)
	}
	return append(texts, d.arguments()...)
}

// arguments returns the texts of a document that everyone on the machine can read
// while the app runs.
func (d *Document) arguments() []*Text {
	var texts []*Text
	for i := range d.Entrypoint {
		texts = append(texts, &d.Entrypoint[i])
	}
	for i := range d.Command {
		texts = append(texts, &d.Command[i])
	}
	if d.HealthCheck != nil {
		for i := range d.HealthCheck.Test {
			texts = append(texts, &d.HealthCheck.Test[i])
		}
	}
	return texts
}

// withoutSecrets returns the other texts of a document.
func (d *Document) withoutSecrets() []*Text {
	texts := []*Text{&d.Image, &d.User, &d.WorkingDirectory, &d.StopSignal}
	for i := range d.Volumes {
		texts = append(texts, &d.Volumes[i].Folder)
	}
	for i := range d.Files {
		texts = append(texts, &d.Files[i].Path, &d.Files[i].From)
	}
	for i := range d.SecretFiles {
		texts = append(texts, &d.SecretFiles[i].Path)
	}
	for i := range d.Tmpfs {
		texts = append(texts, &d.Tmpfs[i].Folder)
	}
	for i := range d.ExtraHosts {
		texts = append(texts, &d.ExtraHosts[i].Name, &d.ExtraHosts[i].Address)
	}
	return texts
}

func (c *converter) hasCopy(text Text) bool {
	return slices.ContainsFunc(text.parts, func(p part) bool {
		_, _, found := c.findCopy(p)
		return found
	})
}

// findCopy returns the longest secret that is in a part of a text, and where.
func (c *converter) findCopy(p part) (*secret, int, bool) {
	var longest *secret
	if p.kind == literalPart || p.kind == givenPart {
		for _, known := range c.secrets {
			if c.isOnlyPath(known) {
				continue
			}
			isLonger := longest == nil || len(known.value) > len(longest.value)
			if len(known.value) >= shortestCopy && isLonger && strings.Contains(p.value, known.value) {
				longest = known
			}
		}
	}
	if longest == nil {
		return nil, 0, false
	}
	return longest, strings.Index(p.value, longest.value), true
}

// isOnlyPath reports whether a secret is only the path of a file that another service has.
// The variable of that service, and the mount of the file, show the path.
func (c *converter) isOnlyPath(known *secret) bool {
	if known.why != becauseOfName || !isOfFile(known.variable) {
		return false
	}
	for _, paths := range c.filePaths {
		if slices.Contains(paths, known.value) {
			return true
		}
	}
	return false
}

// withoutCopies puts secrets in the place of their values. Where Nori takes no secret,
// the text only hides them.
func (c *converter) withoutCopies(text Text, takesSecrets bool) Text {
	var parts []part
	for _, p := range text.parts {
		for {
			found, at, hasOne := c.findCopy(p)
			if !hasOne {
				break
			}
			before, copied := p, part{kind: givenPart, name: found.variable, value: found.value}
			before.value = p.value[:at]
			if takesSecrets {
				copied = part{kind: secretPart, name: found.variable, value: found.value, use: found}
			}
			parts = append(parts, before, copied)
			p.value = p.value[at+len(found.value):]
		}
		parts = append(parts, p)
	}
	return Text{slices.DeleteFunc(parts, func(p part) bool { return p.value == "" && p.kind != missingPart })}
}

// withoutSecrets hides the values of secrets in what the plan says to a person.
func (c *converter) withoutSecrets(text string) string {
	var shown strings.Builder
	for _, p := range c.withoutCopies(literal(text), false).parts {
		if p.kind == givenPart {
			shown.WriteString("${" + p.name + "}")
			continue
		}
		shown.WriteString(p.value)
	}
	return shown.String()
}

var notInSecretName = regexp.MustCompile(`[^A-Za-z0-9_]`)

// maxSecretName leaves space for the number that tells two secrets apart.
const maxSecretName = app.SecretNameMaxLength - len("_1000")

// secretName turns a text into the name of a secret, which ${} can have.
func secretName(text string) string {
	name := notInSecretName.ReplaceAllString(text, "_")
	if name == "" || isDigit(rune(name[0])) {
		name = "_" + name
	}
	return name[:min(len(name), maxSecretName)]
}

// nameSecrets names the secrets that the apps use, puts them in the plan, and says what
// a person has to know about each.
func (c *converter) nameSecrets() {
	users := map[*secret][]string{}
	uses := func(app string, used *secret) {
		if !slices.Contains(users[used], app) {
			users[used] = append(users[used], app)
		}
	}
	for _, name := range c.names {
		for _, text := range c.apps[name].Document.withSecrets() {
			for _, p := range text.parts {
				if p.kind == secretPart {
					uses(name, p.use)
				}
			}
		}
	}
	for _, file := range c.secretFiles {
		uses(file.service, file.use)
	}
	c.secrets = slices.DeleteFunc(c.secrets, func(s *secret) bool { return len(users[s]) == 0 })
	// The one of the .env comes first, so that it keeps its name.
	slices.SortStableFunc(c.secrets, func(a, b *secret) int {
		if byOrigin := cmp.Compare(c.rank(a), c.rank(b)); byOrigin != 0 {
			return byOrigin
		}
		return cmp.Compare(a.variable, b.variable)
	})
	taken := map[string]bool{}
	for _, s := range c.secrets {
		s.name = secretName(s.variable)
		ofApp := secretName(strings.ToUpper(users[s][0]) + "_" + s.variable)
		if taken[s.name] {
			s.name = ofApp
		}
		for i := 2; taken[s.name]; i++ {
			s.name = fmt.Sprintf("%s_%d", ofApp, i)
		}
		taken[s.name] = true
	}
	slices.SortFunc(c.secrets, func(a, b *secret) int { return cmp.Compare(a.name, b.name) })
	for _, s := range c.secrets {
		if err := app.CheckSecret(app.Hidden(s.value)); err != nil {
			c.stop(users[s][0], "", say("%s is a secret, and %s", written(s.name), reason(err)))
		}
		text := say("%s is a secret, because %s", written(s.name), s.why)
		if s.name != s.variable {
			text = say("%s, of %s, is a secret with the name %s, because %s", written(s.variable), written(users[s][0]), written(s.name), s.why)
		}
		switch s.why {
		case becauseOfFile:
			c.warn("", "secrets", text+". If it is not, put it in configs of the Compose file")
		case becauseOfDollar:
			c.warn("", "secrets", text)
		default:
			c.choose("", "secrets", text, c.notSecret(s.variable)...)
		}
		c.plan.Secrets = append(c.plan.Secrets, Secret{Name: s.name, Value: hidden(s.name, s.value), From: s.from, Apps: users[s]})
	}
	for _, file := range c.secretFiles {
		c.apps[file.service].Document.SecretFiles[file.index].Secret = file.use.name
	}
	if c.hasOpenValues() {
		var who said = "no variable is a secret"
		if len(c.secrets) != 0 {
			who = "the other variables are not secrets"
		}
		c.choose("", "secrets", who+", so whoever can read the project sees their values", "--secret <variable>")
	}
	c.checkArguments()
	c.checkVariables()
}

// hasOpenValues reports whether an app has the value of a variable as text, and nobody
// said that it is not a secret.
func (c *converter) hasOpenValues() bool {
	isOpen := func(p part) bool {
		return p.value != "" && p.kind != secretPart && !slices.Contains(c.choices.NotSecrets, p.name)
	}
	for _, name := range c.names {
		document := &c.apps[name].Document
		for i := range document.Variables {
			if v := &document.Variables[i]; !c.isAccepted(v) && slices.ContainsFunc(v.Value.parts, isOpen) {
				return true
			}
		}
		for _, text := range document.arguments() {
			if slices.ContainsFunc(text.parts, func(p part) bool { return p.kind == givenPart && isOpen(p) }) {
				return true
			}
		}
	}
	return false
}

// rank says which of the secrets with the same name keeps it.
func (c *converter) rank(s *secret) int {
	if value, isGiven := c.given[s.variable]; isGiven && value == s.value {
		return 0
	}
	return 1
}

// checkArguments says which secrets end up where every user of the machine can read
// them, and refuses what the document cannot write.
func (c *converter) checkArguments() {
	for _, name := range c.names {
		document := &c.apps[name].Document
		c.checkPrograms(name, document)
		for _, place := range []struct {
			key   said
			texts []Text
		}{{"entrypoint", document.Entrypoint}, {"command", document.Command}, {"healthcheck.test", document.HealthCheck.test()}} {
			var secrets []string
			for _, text := range place.texts {
				for _, secret := range text.Secrets() {
					if !slices.Contains(secrets, secret) {
						secrets = append(secrets, secret)
					}
				}
				if isOff := place.key == "healthcheck.test" && document.HealthCheck.Disabled.Value; !isOff && !text.isWritable() {
					c.stop(name, place.key, "it has a $ right before a secret, which an app of Nori cannot have. Put the text in a variable of the service")
				}
			}
			if len(secrets) != 0 {
				c.warn(name, place.key, say(
					"every user of the machine who can list its processes can read %s here, as with Docker", listed(secrets)))
			}
		}
	}
}

// checkPrograms refuses a secret in the name of the program of a service, or of its health
// check, as the document does. If the command begins with the program because the image has
// no entrypoint, only the machine finds out.
func (c *converter) checkPrograms(service string, document *Document) {
	key, words := said("entrypoint"), document.Entrypoint
	if words != nil && len(words) == 0 {
		key, words = "command", document.Command
	}
	if len(words) != 0 {
		c.refuseSecretIn(service, key, "in the name of the program", words[0])
	}
	test := document.HealthCheck.created().test()
	for i := range test {
		if app.IsLogged(test[0].Value(), i) {
			c.refuseSecretIn(service, "healthcheck.test", "in the name of the program that checks the app", test[i])
		}
	}
}

// refuseSecretIn stops the import if a text, which is somewhere in a service, has a secret.
func (c *converter) refuseSecretIn(service string, key, where said, text Text) {
	for _, p := range text.parts {
		if p.kind == secretPart {
			c.stop(service, key, say(refusesIt+", %s, and %s is one. Its arguments can have one", where, written(p.use.variable)), c.notSecret(p.use.variable)...)
			return
		}
	}
}

// checkVariables refuses the variables that the document cannot write.
func (c *converter) checkVariables() {
	for _, name := range c.names {
		for _, v := range c.apps[name].Document.Variables {
			if !v.Value.isWritable() {
				c.stop(name, say("environment.%s", written(v.Name)), "it has a $ right before a secret, which an app of Nori can have only in a secret",
					say("--secret %s", written(v.Name)))
			}
		}
	}
}

func (h *HealthCheck) test() []Text {
	if h == nil {
		return nil
	}
	return h.Test
}
