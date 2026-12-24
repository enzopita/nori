package compose

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/enzopita/nori/internal/app"
)

// ofMachine is why a folder or a file outside stops the import.
const (
	ofMachine   = "it is a path of the machine, and an app has only its own volumes and files"
	outsideFile = "it is outside the folder of the Compose file, and Nori takes only what is inside"
	engineApp   = "whoever has this socket controls every container of the machine, so no app of Nori has it"
)

var windowsPath = regexp.MustCompile(`^[a-zA-Z]:[\\/]|^\\`)

// beside returns what is at a path beside the Compose file. It reports false if the
// path is anywhere else, or if the caller did not say what is there.
func (s *service) beside(key said, from Text) (Found, bool) {
	name := from.Value()
	clean := path.Clean(name)
	var stop said
	switch {
	case strings.Contains(name, "://"):
		stop = "it is at an address, and Nori takes only what is inside the folder of the Compose file"
	case path.IsAbs(name), strings.HasPrefix(name, "~"), windowsPath.MatchString(name):
		stop = ofMachine
	case clean == "..", strings.HasPrefix(clean, "../"):
		stop = outsideFile
	case clean == ".":
		stop = "it is the folder of the Compose file itself. Name what the app needs in it"
	}
	if stop != "" {
		s.stopAt(key, say("%s: %s", from, stop))
		return Found{}, false
	}
	s.wanted[clean] = true
	found, isKnown := s.source.Found[clean]
	if !isKnown {
		s.stopAt(key, say("%s: nobody said what is there", from))
		return Found{}, false
	}
	return found, true
}

// notUsable says why the import cannot use what is at a path.
func notUsable(from Text, kind FoundKind) said {
	var reason said = "it is neither a file nor a folder"
	switch kind {
	case FoundNothing:
		reason = "there is no such file"
	case FoundEmptyFolder, FoundFolder:
		reason = "it is a folder, and it has to be a file"
	case FoundOutside:
		reason = "a link there leads outside the folder of the Compose file, and Nori takes only what is inside"
	case FoundNotText:
		reason = "it is not text, and Nori takes only files of text"
	case FoundTooLarge:
		reason = say("it is too large: what the import takes has at most %s MiB, in %s files", amount(MaxSize>>20), amount(MaxFiles))
	case FoundUnreadable:
		reason = "it cannot be read"
	case FoundFile, FoundSpecial:
	}
	return say("%s: %s", from, reason)
}

// mounted is something that a service has in a folder.
type mounted struct {
	types.ServiceVolumeConfig
	loaded option
	item   any // as the file has it
}

// mounts converts what a service has in its folders.
func (s *service) mounts(key said, value any) {
	items, isList := value.([]any)
	if !isList {
		s.stopAt(key, notCompose)
		return
	}
	var all []*mounted
	for _, item := range items {
		loaded, ok := s.load(key, []any{item})
		if !ok {
			continue
		}
		for _, mount := range loaded.Volumes {
			// As in Compose, the last one at a path of the container wins.
			all = slices.DeleteFunc(all, func(m *mounted) bool { return path.Clean(m.Target) == path.Clean(mount.Target) })
			all = append(all, &mounted{mount, loaded, item})
		}
	}
	for _, one := range all {
		s.mount(key, one.loaded, one)
	}
}

// hidesReadOnly reports whether the .env says if a mount is only to read, in read_only or
// in the options at the end of a text such as data:/data:ro.
func (s *service) hidesReadOnly(key said, mount *mounted) bool {
	if _, isText := mount.item.(string); !isText {
		return len(s.givenIn(key, mount.item, "read_only")) != 0
	}
	text := mount.loaded.texts[0]
	value := text.Value()
	options := strings.LastIndex(value, ":") + 1
	return !path.IsAbs(value[options:]) && text.slice(options, len(value)).has(givenPart)
}

func (s *service) mount(key said, loaded option, mount *mounted) {
	from := loaded.text(mount.Source)
	if base := path.Base(mount.Source); base == "docker.sock" || base == "podman.sock" {
		s.stopAt(key, say("%s: %s", from, said(engineApp)), say("--without %s", written(s.name)))
		return
	}
	switch {
	case mount.Bind != nil && mount.Bind.Propagation != "":
		s.stopAt(key, "Nori does not know how to share what is mounted inside a folder")
		return
	case mount.Volume != nil && (mount.Volume.NoCopy || mount.Volume.Subpath != ""):
		s.stopAt(key, "Nori only gives an app a whole volume, which can start with files of the image")
		return
	}
	switch mount.Type {
	case types.VolumeTypeVolume:
		s.namedVolume(key, loaded, mount)
	case types.VolumeTypeBind:
		s.pathMount(key, loaded, mount)
	case types.VolumeTypeTmpfs:
		if !s.claim(key, mount.Target) {
			return
		}
		made := Tmpfs{Folder: loaded.cleaned(mount.Target)}
		ofFile, _ := mount.item.(map[string]any)
		options, _ := ofFile["tmpfs"].(map[string]any)
		if mount.Tmpfs != nil && options["size"] != nil {
			made.Size = number(loaded, int64(mount.Tmpfs.Size))
		}
		if mount.Tmpfs != nil && options["mode"] != nil {
			mode := ""
			if mount.Tmpfs.Mode != 0 {
				mode = fmt.Sprintf("%03o", mount.Tmpfs.Mode)
			}
			made.Mode = loaded.changed(mode)
		}
		s.document.Tmpfs = append(s.document.Tmpfs, made)
	default:
		s.stopAt(key, "an app has only volumes, files and folders in memory")
	}
}

// namedVolume puts a volume of the project in the app.
func (s *service) namedVolume(key said, loaded option, mount *mounted) {
	if mount.Source == "" {
		// The volume of Docker has no name. Nori needs one.
		s.addVolume(key, "of "+s.name+" "+mount.Target, Text{}, loaded, mount, Text{})
		return
	}
	volumes, _ := s.file["volumes"].(map[string]any)
	configuration, isDeclared := volumes[mount.Source]
	name := loaded.text(mount.Source)
	if !isDeclared {
		s.stopAt(key, say("the file does not have the volume %s in volumes", name))
		return
	}
	s.checkVolume(name, configuration)
	s.addVolume(key, "named "+mount.Source, name, loaded, mount, Text{})
}

// checkVolume says what of a volume of the file Nori does not do, once.
func (s *service) checkVolume(name Text, value any) {
	if s.volumes["named "+name.Value()] != nil {
		return
	}
	configuration, isMapping := value.(map[string]any)
	if !isMapping && value != nil {
		s.stop("", say("volumes.%s", name), notCompose)
	}
	for _, option := range slices.Sorted(maps.Keys(configuration)) {
		key, content := say("volumes.%s.%s", name, written(option)), configuration[option]
		switch {
		case option == "name", strings.HasPrefix(option, "x-"):
		case content == nil && slices.Contains([]string{"driver", "driver_opts", "external", "labels"}, option):
		case option == "labels":
			s.differ("", key, noLabels)
		case option == "external":
			if content != false && content != "false" {
				s.differ("", key, "Nori does not use a volume of Docker. The project gets a new one, without its data")
			}
		case option == "driver" && content == "local":
		default:
			s.stop("", key, "every volume of Nori is a folder of the machine that only the project uses, and has no options")
		}
	}
}

var notInVolumeName = regexp.MustCompile(`[^a-z0-9_-]+`)

// maxVolumeName leaves space for the number that tells two volumes apart.
const maxVolumeName = app.VolumeNameMaxLength - len("-1000")

// volumeName returns the name of a volume, which the plan shows: the wanted one, or one
// from where the app has the volume. A name of which the plan has to hide a part is none.
func (s *service) volumeName(wanted, target Text) string {
	for _, text := range []Text{wanted, joined(literal(s.name), target)} {
		name := strings.Trim(notInVolumeName.ReplaceAllString(strings.ToLower(text.Value()), "-"), "-_")
		if name != "" && !text.has(givenPart) {
			return name
		}
	}
	return s.name + "-data"
}

// addVolume puts a volume in the app. What it comes from is the same for every service
// that shares it.
func (s *service) addVolume(key said, source string, wanted Text, loaded option, mount *mounted, folder Text) {
	if !s.claim(key, mount.Target) {
		return
	}
	volume := s.volumes[source]
	if volume == nil {
		name := s.volumeName(wanted, loaded.text(mount.Target))
		name = strings.TrimRight(name[:min(len(name), maxVolumeName)], "-_")
		volume = &Volume{Name: name, Folder: folder}
		for i := 2; s.hasVolume(volume.Name); i++ {
			volume.Name = fmt.Sprintf("%s-%d", name, i)
		}
		s.volumes[source] = volume
	}
	if !slices.Contains(volume.Apps, s.name) {
		volume.Apps = append(volume.Apps, s.name)
	}
	if mount.ReadOnly || s.hidesReadOnly(key, mount) {
		s.differ(s.name, key, say("the app can also write in the volume %s, because no volume of Nori is only to read", written(volume.Name)))
	}
	s.document.Volumes = append(s.document.Volumes, Mount{Volume: volume.Name, Folder: loaded.text(mount.Target)})
}

func (c *converter) hasVolume(name string) bool {
	for _, volume := range c.volumes {
		if volume.Name == name {
			return true
		}
	}
	return false
}

// pathMount converts a file or a folder that Docker takes from the machine.
func (s *service) pathMount(key said, loaded option, mount *mounted) {
	from, target := loaded.text(mount.Source), loaded.cleaned(mount.Target)
	clean := path.Clean(mount.Source)
	uses := s.folderUses(from)
	s.asFiles[clean] = s.asFiles[clean] || slices.Contains(uses, FolderAsFiles)
	found, ok := s.beside(key, from)
	if !ok {
		return
	}
	asVolume := func() {
		name := from
		if !from.has(givenPart) {
			name = literal(clean)
		}
		s.addVolume(key, "folder "+clean, name, loaded, mount, from)
	}
	switch found.Kind {
	case FoundFile, FoundNothing, FoundEmptyFolder:
		if len(uses) != 0 {
			s.stopAt(key, say("--folder changes nothing, because %s is not a folder with something in it", from))
		}
	default:
	}
	// There are no files that a folder like this could become, so it is no choice.
	const correctPath said = "correct the path in volumes of the Compose file"
	switch {
	case found.Kind == FoundFile:
		if !mount.ReadOnly || s.hidesReadOnly(key, mount) {
			s.differ(s.name, key, say("the app can only read %s, a configuration file", from))
		}
		s.addFile(key, File{Path: target, Content: found.Content, From: from, Executable: Number[bool]{Value: found.Executable}})
	case found.Kind == FoundNothing:
		asVolume()
		s.warn(s.name, key, say("%s does not exist, so it becomes a volume, as a folder. If the app needs a file or a folder of yours there, put it at that path, or %s", from, correctPath))
	case found.Kind == FoundEmptyFolder:
		asVolume()
		s.warn(s.name, key, say("%s is an empty folder, so it becomes a volume. If the app needs files from it, put them there, or %s", from, correctPath))
	case found.Kind == FoundFolder && len(uses) == 0:
		s.stopAt(key, say(
			"%s is a folder with something in it. Say whether it becomes configuration files, which the app can only read, or a new volume, which starts without what the folder has", from),
			folderOption(from, FolderAsFiles), folderOption(from, FolderAsVolume))
	case found.Kind == FoundFolder && len(uses) > 1:
		s.stopAt(key, say("--folder says two things about %s. Give it only once", from))
	case found.Kind == FoundFolder && uses[0] == FolderAsVolume:
		asVolume()
		s.choose(s.name, key, say("%s becomes a new volume, without what the folder has", from), folderOption(from, FolderAsFiles))
	case found.Kind == FoundFolder:
		s.folderFiles(key, clean, from, target)
	default:
		s.stopAt(key, notUsable(from, found.Kind))
	}
}

// folderOption returns the option that says what a folder becomes.
func folderOption(from Text, use FolderUse) said {
	return say("--folder %s=%s", written(path.Clean(from.Shown())), said(use))
}

// folderUses returns what a person chose for a folder, by its path as they see it too. It
// is one use, unless the choices are not the same.
func (s *service) folderUses(from Text) []FolderUse {
	var uses []FolderUse
	for _, choice := range s.choices.Folders {
		name := path.Clean(choice.Path)
		if name != path.Clean(from.Value()) && name != path.Clean(from.Shown()) {
			continue
		}
		s.usedFolders[choice.Path] = true
		if !slices.Contains(uses, choice.Use) {
			uses = append(uses, choice.Use)
		}
	}
	return uses
}

// folderFiles makes a configuration file of each file in a folder.
func (s *service) folderFiles(key said, folder string, from, target Text) {
	var names []string
	for name := range s.source.Found {
		if strings.HasPrefix(name, folder+"/") {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		s.stopAt(key, say("there is no file in %s that could become a configuration file", from), folderOption(from, FolderAsVolume))
		return
	}
	slices.Sort(names)
	if target.Value() == "/" { // which what is inside starts with
		target = Text{}
	}
	for _, name := range names {
		inside := literal(strings.TrimPrefix(name, folder))
		file := joined(from, inside)
		found := s.source.Found[name]
		if found.Kind != FoundFile {
			s.stopAt(key, notUsable(file, found.Kind))
			continue
		}
		s.addFile(key, File{Path: joined(target, inside), Content: found.Content, From: file, Executable: Number[bool]{Value: found.Executable}})
	}
	become := say("the %s files of %s become configuration files", amount(len(names)), from)
	if len(names) == 1 {
		become = say("the only file of %s becomes a configuration file", from)
	}
	s.choose(s.name, key, become+", which the app can only read", folderOption(from, FolderAsVolume))
}

func (s *service) addFile(key said, file File) {
	if s.claim(key, file.Path.Value()) {
		s.document.Files = append(s.document.Files, file)
	}
}

// shared is a configuration or a secret of the file that a service has as a file.
type shared struct {
	types.FileReferenceConfig
	loaded option
	item   any    // as the service has it
	text   Text   // its content
	from   Text   // path beside the Compose file, if any
	origin Origin // of the content
	isRun  bool   // whether a program can run the file
}

// sharedFiles returns what a service takes from configs or from secrets.
func (s *service) sharedFiles(key said, value any) []*shared {
	items, isList := value.([]any)
	if !isList {
		s.stopAt(key, notCompose)
		return nil
	}
	var all []*shared
	for _, item := range items {
		loaded, ok := s.load(key, []any{item})
		if !ok {
			continue
		}
		var references []types.FileReferenceConfig
		for _, one := range loaded.Configs {
			references = append(references, types.FileReferenceConfig(one))
		}
		for _, one := range loaded.Secrets {
			references = append(references, types.FileReferenceConfig(one))
		}
		for _, reference := range references {
			if !s.canShow(key, loaded.text(reference.Source).Hidden()) {
				continue
			}
			if one, ok := s.sharedFile(key, reference.Source); ok {
				one.FileReferenceConfig, one.loaded, one.item = reference, loaded, item
				all = append(all, &one)
			}
		}
	}
	return all
}

// sharedFile finds the content of a configuration or of a secret of the file.
func (s *service) sharedFile(section said, name string) (shared, bool) {
	all, _ := s.file[string(section)].(map[string]any)
	configuration, _ := all[name].(map[string]any)
	var found shared
	hasContent := false
	for _, option := range slices.Sorted(maps.Keys(configuration)) {
		at := say("%s.%s.%s", section, written(name), written(option))
		content, isText := configuration[option].(string)
		switch {
		case option == "name", option == "labels", strings.HasPrefix(option, "x-"):
			continue
		case configuration[option] == nil && slices.Contains([]string{"file", "environment", "content", "external"}, option):
			continue
		case option == "file" && isText:
			from, isWhole := s.expandPlain(at, content)
			if !isWhole {
				return shared{}, false
			}
			file, ok := s.beside(at, from)
			if !ok {
				return shared{}, false
			}
			if file.Kind != FoundFile {
				s.stopAt(at, notUsable(from, file.Kind))
				return shared{}, false
			}
			found.text, found.from, found.origin, found.isRun = hidden(name, file.Content), from, FromFile, file.Executable
		case option == "environment" && isText:
			text, isWhole := s.expand(at, "${"+content+"}")
			if !isWhole {
				return shared{}, false
			}
			found.text, found.origin = text, cmp.Or(s.origins[content], FromComposeFile)
		case option == "content" && isText:
			text, isWhole := s.expand(at, content)
			if !isWhole {
				return shared{}, false
			}
			found.text, found.origin = text, FromComposeFile
		default:
			var reason said = unknownKey
			if option == "external" {
				reason = "it is outside the file, and Nori cannot see what it has"
			}
			s.stopAt(at, reason)
			return shared{}, false
		}
		hasContent = true
	}
	if !hasContent {
		s.stopAt(section, say("the file does not say what %s has", written(name)))
	}
	return found, hasContent
}

func (s *service) configs(key said, value any) {
	for _, one := range s.sharedFiles(key, value) {
		if one.text.has(secretPart) {
			names := one.text.names(secretPart)
			s.stopAt(say("%s.%s", key, written(one.Source)),
				say(refusesIt+": a configuration file is text that everyone who reads the app sees. It has %s", listed(names)),
				s.notSecret(names[0])...)
			continue
		}
		target := one.Target
		if target == "" {
			target = "/" + one.Source
		}
		isGiven := len(s.givenIn(key, one.item, "uid")) != 0 || len(s.givenIn(key, one.item, "gid")) != 0
		if isGiven || one.UID != "" && one.UID != "0" || one.GID != "" && one.GID != "0" {
			s.differ(s.name, key, say("the file of %s belongs to root, and the app can only read it", written(one.Source)))
		}
		isRun := Number[bool]{Value: one.isRun}
		if one.Mode != nil {
			isRun = number(one.loaded, *one.Mode&0o111 != 0)
		}
		s.addFile(key, File{Path: one.loaded.cleaned(target), Content: one.text.Value(), From: one.from, Executable: isRun})
	}
}

func (s *service) secretFilesOf(key said, value any) {
	for _, one := range s.sharedFiles(key, value) {
		if one.text.Value() == "" {
			s.stopAt(key, say("%s is empty, and a secret is not", written(one.Source)))
			continue
		}
		target := one.Target
		if target == "" {
			target = one.Source
		}
		if !path.IsAbs(target) {
			target = path.Join("/run/secrets", target)
		}
		if !s.claim(key, target) {
			continue
		}
		made := SecretFile{
			Path: one.loaded.text(target), User: one.loaded.text(one.UID), Group: one.loaded.text(one.GID), Mode: Number[int64]{Value: 0o444},
		}
		if one.Mode != nil {
			made.Mode = number(one.loaded, int64(*one.Mode))
		}
		use := s.keep(one.Source, one.text.Value(), one.origin, becauseOfFile)
		use.why = becauseOfFile // also if a variable has it, because no option takes the file away
		s.secretFiles = append(s.secretFiles, secretFile{s.name, len(s.document.SecretFiles), use})
		s.document.SecretFiles = append(s.document.SecretFiles, made)
	}
}
