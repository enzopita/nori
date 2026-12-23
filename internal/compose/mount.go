package compose

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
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
func (s *service) beside(key string, from Text) (Found, bool) {
	name := from.Value()
	clean := path.Clean(name)
	stop := ""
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
		s.stopAt(key, fmt.Sprintf("%s: %s", from, stop))
		return Found{}, false
	}
	s.wanted[clean] = true
	found, isKnown := s.source.Found[clean]
	if !isKnown {
		s.stopAt(key, fmt.Sprintf("%s: nobody said what is there", from))
		return Found{}, false
	}
	return found, true
}

// notUsable says why the import cannot use what is at a path.
func notUsable(from Text, kind FoundKind) string {
	reason := "it is neither a file nor a folder"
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
		reason = fmt.Sprintf("it is too large: what the import takes has at most %d MiB, in %d files", MaxSize>>20, MaxFiles)
	case FoundUnreadable:
		reason = "it cannot be read"
	case FoundFile, FoundSpecial:
	}
	return fmt.Sprintf("%s: %s", from, reason)
}

// mounts converts what a service has in its folders.
func (s *service) mounts(key string, value any) {
	items, isList := value.([]any)
	if !isList {
		s.stopAt(key, notCompose)
		return
	}
	type mounted struct {
		loaded option
		mount  types.ServiceVolumeConfig
	}
	var all []*mounted
	for _, item := range items {
		loaded, ok := s.load(key, []any{item})
		if !ok {
			continue
		}
		for _, mount := range loaded.Volumes {
			// As in Compose, the last one at a path of the container wins.
			all = slices.DeleteFunc(all, func(m *mounted) bool { return path.Clean(m.mount.Target) == path.Clean(mount.Target) })
			all = append(all, &mounted{loaded, mount})
		}
	}
	for _, one := range all {
		s.mount(key, one.loaded, one.mount)
	}
}

func (s *service) mount(key string, loaded option, mount types.ServiceVolumeConfig) {
	from := loaded.text(mount.Source)
	if base := path.Base(mount.Source); base == "docker.sock" || base == "podman.sock" {
		s.stopAt(key, fmt.Sprintf("%s: %s", from, engineApp), "--without "+s.name)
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
		made := Tmpfs{Folder: loaded.text(mount.Target)}
		if mount.Tmpfs != nil && mount.Tmpfs.Size != 0 {
			made.Options = append(made.Options, loaded.changed(fmt.Sprintf("size=%d", mount.Tmpfs.Size)))
		}
		if mount.Tmpfs != nil && mount.Tmpfs.Mode != 0 {
			made.Options = append(made.Options, loaded.changed("mode="+strconv.FormatUint(uint64(mount.Tmpfs.Mode), 8)))
		}
		s.document.Tmpfs = append(s.document.Tmpfs, made)
	default:
		s.stopAt(key, "an app has only volumes, files and folders in memory")
	}
}

// namedVolume puts a volume of the project in the app.
func (s *service) namedVolume(key string, loaded option, mount types.ServiceVolumeConfig) {
	if mount.Source == "" {
		// The volume of Docker has no name. Nori needs one.
		s.addVolume(key, "of "+s.name+" "+mount.Target, s.name+mount.Target, loaded, mount, Text{})
		return
	}
	volumes, _ := s.file["volumes"].(map[string]any)
	configuration, isDeclared := volumes[mount.Source]
	if !isDeclared {
		s.stopAt(key, fmt.Sprintf("the file does not have the volume %s in volumes", loaded.text(mount.Source)))
		return
	}
	s.checkVolume(mount.Source, configuration)
	name := mount.Source
	if loaded.text(name).has(givenPart) {
		name = s.name + mount.Target // the plan shows the names of volumes
	}
	s.addVolume(key, "named "+mount.Source, name, loaded, mount, Text{})
}

// checkVolume says what of a volume of the file Nori does not do, once.
func (s *service) checkVolume(name string, value any) {
	if s.volumes["named "+name] != nil {
		return
	}
	configuration, _ := value.(map[string]any)
	for _, option := range slices.Sorted(maps.Keys(configuration)) {
		key, content := "volumes."+name+"."+option, configuration[option]
		switch {
		case content == nil, option == "name", strings.HasPrefix(option, "x-"):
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

// addVolume puts a volume in the app. What it comes from is the same for every service
// that shares it.
func (s *service) addVolume(key, source, wanted string, loaded option, mount types.ServiceVolumeConfig, folder Text) {
	if !s.claim(key, mount.Target) {
		return
	}
	volume := s.volumes[source]
	if volume == nil {
		name := strings.Trim(notInVolumeName.ReplaceAllString(strings.ToLower(wanted), "-"), "-_")
		if name == "" {
			name = s.name + "-data"
		}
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
	if mount.ReadOnly {
		s.differ(s.name, key, fmt.Sprintf("the app can also write in the volume %s, because no volume of Nori is only to read", volume.Name))
	}
	s.document.Volumes = append(s.document.Volumes, Mount{Volume: volume.Name, Folder: loaded.text(mount.Target)})
}

// checkVolumes refuses the volumes that no app can have, by the rules of the document of
// an app.
func (c *converter) checkVolumes() {
	for _, name := range c.names {
		var used []app.UsedVolume
		areFine := true
		for _, mount := range c.apps[name].Document.Volumes {
			volume := app.UsedVolume{Name: mount.Volume, Folder: path.Clean(mount.Folder.Value())}
			used = append(used, volume)
			// One at a time, because the document only says what is wrong with the first one.
			if err := cannotUse(volume); err != nil {
				c.stop(name, "volumes", fmt.Sprintf("%s: %s", mount.Folder, err))
				areFine = false
			}
		}
		if err := cannotUse(used...); areFine && err != nil {
			c.stop(name, "volumes", err.Error())
		}
	}
}

// cannotUse returns why no app can have these volumes, if that is so.
func cannotUse(volumes ...app.UsedVolume) error {
	err := app.CheckVolumes(volumes)
	if invalid, ok := errors.AsType[app.InvalidError](err); ok {
		return invalid.Reason
	}
	return err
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
func (s *service) pathMount(key string, loaded option, mount types.ServiceVolumeConfig) {
	from, target := loaded.text(mount.Source), loaded.text(mount.Target)
	found, ok := s.beside(key, from)
	if !ok {
		return
	}
	clean := path.Clean(mount.Source)
	asVolume := func(text string, options ...string) {
		name := strings.ReplaceAll(clean, "/", "-")
		if from.has(givenPart) {
			name = s.name + mount.Target
		}
		s.addVolume(key, "folder "+clean, name, loaded, mount, from)
		s.choose(s.name, key, text, options...)
	}
	const correctPath = "correct the path in volumes of the Compose file" // no option changes these
	use, hasUse := s.folderUse(from)
	switch {
	case found.Kind == FoundFile:
		if !mount.ReadOnly {
			s.differ(s.name, key, fmt.Sprintf("the app can only read %s, a configuration file", from))
		}
		s.addFile(key, File{Path: target, Content: found.Content, From: from, Executable: found.Executable})
	case found.Kind == FoundNothing:
		asVolume(fmt.Sprintf("%s does not exist, so it becomes a volume, as a folder. If the app needs a file or a folder of yours there, put it at that path, or %s", from, correctPath))
	case found.Kind == FoundEmptyFolder:
		asVolume(fmt.Sprintf("%s is an empty folder, so it becomes a volume. If the app needs files from it, put them there, or %s", from, correctPath))
	case found.Kind == FoundFolder && !hasUse:
		option := "--folder " + path.Clean(from.Shown())
		s.stopAt(key, fmt.Sprintf(
			"%s is a folder with something in it. Say whether it becomes configuration files, which the app can only read, or a new volume, which starts without what the folder has", from),
			option+"=files", option+"=volume")
	case found.Kind == FoundFolder && use == FolderAsVolume:
		asVolume(fmt.Sprintf("%s becomes a new volume, without what the folder has", from), "--folder "+path.Clean(from.Shown())+"=files")
	case found.Kind == FoundFolder:
		s.folderFiles(key, clean, from, mount.Target)
	default:
		s.stopAt(key, notUsable(from, found.Kind))
	}
}

// folderUse returns what a person chose for a folder, by its path as they see it too.
func (s *service) folderUse(from Text) (FolderUse, bool) {
	for _, name := range []string{path.Clean(from.Value()), path.Clean(from.Shown())} {
		if use, isChosen := s.choices.Folders[name]; isChosen {
			s.usedFolders[name] = true
			return use, true
		}
	}
	return "", false
}

// folderFiles makes a configuration file of each file in a folder.
func (s *service) folderFiles(key, folder string, from Text, target string) {
	var names []string
	for name := range s.source.Found {
		if strings.HasPrefix(name, folder+"/") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		inside := strings.TrimPrefix(name, folder)
		file := Text{append(slices.Clone(from.parts), part{value: inside})}
		found := s.source.Found[name]
		if found.Kind != FoundFile {
			s.stopAt(key, notUsable(file, found.Kind))
			continue
		}
		s.addFile(key, File{Path: literal(path.Join(target, inside)), Content: found.Content, From: file, Executable: found.Executable})
	}
	s.choose(s.name, key, fmt.Sprintf("the %d files of %s become configuration files, which the app can only read", len(names), from),
		"--folder "+path.Clean(from.Shown())+"=volume")
}

func (s *service) addFile(key string, file File) {
	if s.claim(key, file.Path.Value()) {
		s.document.Files = append(s.document.Files, file)
	}
}

// checkFiles stops the import if the configuration files of the app are too large.
func (s *service) checkFiles() {
	total := 0
	for _, file := range s.document.Files {
		total += len(file.Content)
		if len(file.Content) > maxFile {
			s.stopAt("", fmt.Sprintf("%s has more than %d KiB, which is the limit of a configuration file", file.Path, maxFile>>10))
		}
	}
	if total > maxFilesOfApp {
		s.stopAt("", fmt.Sprintf("its configuration files have more than %d MiB together", maxFilesOfApp>>20))
	}
}

// shared is a configuration or a secret of the file that a service has as a file.
type shared struct {
	types.FileReferenceConfig
	loaded option
	text   Text   // its content
	from   Text   // path beside the Compose file, if any
	origin Origin // of the content
	isRun  bool   // whether a program can run the file
}

// sharedFiles returns what a service takes from configs or from secrets.
func (s *service) sharedFiles(key string, value any) []*shared {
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
			if one, ok := s.sharedFile(key, reference.Source); ok {
				one.FileReferenceConfig, one.loaded = reference, loaded
				all = append(all, &one)
			}
		}
	}
	return all
}

// sharedFile finds the content of a configuration or of a secret of the file.
func (s *service) sharedFile(section, name string) (shared, bool) {
	all, _ := s.file[section].(map[string]any)
	configuration, _ := all[name].(map[string]any)
	key := section + "." + name
	var found shared
	hasContent := false
	for _, option := range slices.Sorted(maps.Keys(configuration)) {
		at := key + "." + option
		content, isText := configuration[option].(string)
		switch {
		case configuration[option] == nil, option == "name", option == "labels", strings.HasPrefix(option, "x-"):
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
			reason := unknownKey
			if option == "external" {
				reason = "it is outside the file, and Nori cannot see what it has"
			}
			s.stopAt(at, reason)
			return shared{}, false
		}
		hasContent = true
	}
	if !hasContent {
		s.stopAt(section, fmt.Sprintf("the file does not say what %s has", name))
	}
	return found, hasContent
}

func (s *service) configs(key string, value any) {
	for _, one := range s.sharedFiles(key, value) {
		if one.text.has(secretPart) {
			names := one.text.names(secretPart)
			s.stopAt(key+"."+one.Source, refusesIt+": a configuration file is text that everyone who reads the app sees. It has "+strings.Join(names, ", "),
				s.notSecret(names[0])...)
			continue
		}
		target := one.Target
		if target == "" {
			target = "/" + one.Source
		}
		if one.UID != "" && one.UID != "0" || one.GID != "" && one.GID != "0" {
			s.differ(s.name, key, fmt.Sprintf("the file of %s belongs to root, and the app can only read it", one.Source))
		}
		isRun := one.isRun
		if one.Mode != nil {
			isRun = *one.Mode&0o111 != 0
		}
		s.addFile(key, File{Path: one.loaded.text(target), Content: one.text.Value(), From: one.from, Executable: isRun})
	}
}

func (s *service) secretFilesOf(key string, value any) {
	for _, one := range s.sharedFiles(key, value) {
		if one.text.Value() == "" {
			s.stopAt(key, one.Source+" is empty, and a secret is not")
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
