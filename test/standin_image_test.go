package test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// digestOfImage is of every image that the stand-in for Podman downloads, until a test
// calls downloadsVersion.
const digestOfImage = "sha256:aa0fa572d0630601cc88d8f42cd617c4703cef2448bef4a1dbfdcd7c64c39e8a"

// configOfImage is what every image has: the program of nginx.
const configOfImage = `{"Entrypoint":["/docker-entrypoint.sh"],"Cmd":["nginx","-g","daemon off;"],"Volumes":null}`

// askToDownload is how nori begins to ask Podman for an image.
const askToDownload = "--events-backend none pull "

// podmanForImages is the part of the stand-in for Podman that has images. As with the
// real one, a name is of one image at a time, one without a name stays, and an image
// that is in a container, or that has two names, is not deleted by its ID. A digest finds
// an image only while the image has a name of the same repository.
//
// A test changes what a download does with pull.sh, which has the file with the
// credentials in $4 and the image in $5. The registry has every version of an image, and
// image.json is the one that its tags have now. An image that is downloaded keeps data in
// the folders of image-volumes, and has a health check if there is an image-has-check.
const podmanForImages = `"` + askToDownload + `--quiet --authfile "*)
	shift 2
	[ -e "$HOME/pull.sh" ] && . "$HOME/pull.sh"
	version=$(cat "$HOME/image.json" 2>/dev/null ||
		echo '[{"Digest":"` + digestOfImage + `","Os":"linux","Architecture":"` + runtime.GOARCH + `","Config":` + configOfImage + `}]')
	version="${version%null*}$(cat "$HOME/image-volumes" 2>/dev/null || echo null)${version##*null}"
	[ -e "$HOME/image-has-check" ] && version="${version%\}]},\"Healthcheck\":{\"Test\":[\"CMD-SHELL\",\"/of-the-image\"]}}]"
	digest=${version#*'"Digest":"'}
	digest=${digest%%'"'*}
	case "$5" in *@*)
		version="${version%%"$digest"*}${5#*@}${version#*"$digest"}"
		digest=${5#*@} ;;
	esac
	if read -r first other 2>/dev/null <"$HOME/other-digest" && [ "$digest" = "$other" ]; then
		version=$(echo "$version" | sed "s/$other/$first/")
		digest=$first
	fi
	id=$(printf %s "$digest" | sha256sum)
	id=${id%% *}
	mkdir -p "$HOME/images/$id"
	exec 9>"$HOME/images.lock"
	flock 9
	touch "$HOME/images/$id/names"
	for names in "$HOME"/images/*/names; do
		grep -vxF -- "$5" "$names" >"$names.new"
		mv "$names.new" "$names"
	done
	echo "$5" >>"$HOME/images/$id/names"
	echo "$version" >"$HOME/images/$id/version.new" # whoever inspects the image reads all of it
	mv "$HOME/images/$id/version.new" "$HOME/images/$id/version"
	echo "$id" ;;
"image inspect "*)
	id=$3
	case "$3" in *@*)
		id=$(printf %s "${3#*@}" | sha256sum)
		id=${id%% *}
		case " $(tr '\n' ' ' 2>/dev/null <"$HOME/images/$id/names")" in
		*" ${3%@*}"[:@]*) ;;
		*) id=without-a-name ;;
		esac ;;
	esac
	if [ ! -e "$HOME/images/$id/version" ]; then
		echo "Error: $3: image not known" >&2
		exit 125
	fi
	if grep -qx unreadable "$HOME/images/$id/damage" 2>/dev/null; then
		echo "Error: readlink $HOME/.local/share/containers/storage/overlay: invalid argument" >&2
		exit 125
	fi
	version=$(cat "$HOME/images/$id/version")
	if read -r digest other 2>/dev/null <"$HOME/other-digest"; then
		version=$(echo "$version" | sed "s/$digest/$other/")
	fi
	echo "[{\"Id\":\"$id\",${version#??}" ;;
"image ls --all --format json")
	list=
	for version in "$HOME"/images/*/version; do
		[ -e "$version" ] || continue
		image=${version%/version}
		list="$list,{\"Id\":\"${image##*/}\",\"Names\":[$(sed 's/.*/"&"/' "$image/names" | paste -sd, -)],\"Containers\":$(cat "$image/containers" 2>/dev/null || echo 0)}"
	done
	echo "[${list#,}]" ;;
"rmi --no-prune "*)
	shift 2
	for name; do
		image="$HOME/images/$name"
		if [ ! -e "$image/names" ]; then
			names=$(grep -lxF -- "$name" "$HOME"/images/*/names) || { echo "Error: $name: image not known" >&2; exit 1; }
			image=${names%/names}
			grep -vxF -- "$name" "$names" >"$names.new" && mv "$names.new" "$names" && continue
		elif [ "$(wc -l <"$image/names")" -gt 1 ]; then
			echo "Error: unable to delete image \"$name\" by ID with more than one tag: please force removal" >&2
			exit 125
		fi
		if [ -e "$image/containers" ]; then
			echo "Error: image used by 0123456789ab: image is in use by a container" >&2
			exit 2
		fi
		rm -r "$image"
	done ;;`

// folderOfImage is where the stand-in for Podman has the version of an image that has a
// digest. The name of the folder is the ID of the image.
func (c *computer) folderOfImage(digest string) string {
	id := sha256.Sum256([]byte(digest))
	return filepath.Join(c.home, "images", hex.EncodeToString(id[:]))
}

// saysDigest makes Podman name an image by another digest than the one that it was
// downloaded with, which is still of the same image.
func (c *computer) saysDigest(digest, other string) {
	c.t.Helper()
	c.keepsFile("other-digest", digest+" "+other+"\n")
}

// hasImage reports whether Podman has the version of an image that has a digest.
func (c *computer) hasImage(digest string) bool {
	c.t.Helper()
	_, err := os.Stat(filepath.Join(c.folderOfImage(digest), "version"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		c.t.Fatal(err)
	}
	return err == nil
}

// What a loss of power can do to the files of an image: Podman cannot read it, or reads it
// and says nothing of a file that is empty.
const (
	unreadable    = "unreadable"
	withEmptyFile = "with-empty-file"
)

// damagesImage leaves the version of an image that has a digest as a loss of power can. If
// Podman does not list the image yet, those are the files that a download left halfway,
// which the next one takes as they are. They go away only with the image.
func (c *computer) damagesImage(digest, damage string) {
	c.t.Helper()
	c.write(filepath.Join(c.folderOfImage(digest), "damage"), damage+"\n", 0o600)
}

// isDamaged reports whether the version of an image that has a digest is still as
// damagesImage left it.
func (c *computer) isDamaged(digest string) bool {
	c.t.Helper()
	_, err := os.Stat(filepath.Join(c.folderOfImage(digest), "damage"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		c.t.Fatal(err)
	}
	return err == nil
}

// losesImages removes every image of Podman, as a person can.
func (c *computer) losesImages() {
	c.t.Helper()
	if err := os.RemoveAll(filepath.Join(c.home, "images")); err != nil {
		c.t.Fatal(err)
	}
}

// runsWithoutNori creates a container of a person with the version of an image that has
// a digest.
func (c *computer) runsWithoutNori(digest string) {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.folderOfImage(digest), "containers"), []byte("1"), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

// pullsWithoutNori downloads an image as a person does.
func (c *computer) pullsWithoutNori(image string) {
	c.t.Helper()
	command := exec.CommandContext(c.t.Context(), filepath.Join(c.home, "bin", "podman"),
		append(strings.Fields(askToDownload), "--quiet", "--authfile", "/dev/null", image)...)
	command.Env = []string{"HOME=" + c.home, "PATH=" + os.Getenv("PATH")}
	if output, err := command.CombinedOutput(); err != nil {
		c.t.Fatalf("podman pull: %v: %s", err, output)
	}
}

// pullsWith runs a script each time that Podman downloads an image.
func (c *computer) pullsWith(script string) {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.home, "pull.sh"), []byte(script), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

// downloadsVersion makes every tag have a version of an image from now on, with a digest
// and an architecture.
func (c *computer) downloadsVersion(digest, architecture string) {
	c.t.Helper()
	c.downloadsConfig(digest, architecture, configOfImage)
}

// downloadsWithoutEntrypoint makes every tag have an image with a command and no
// entrypoint from now on.
func (c *computer) downloadsWithoutEntrypoint() {
	c.t.Helper()
	c.downloadsConfig(version2, runtime.GOARCH, `{"Entrypoint":null,"Cmd":["nginx"],"Volumes":null}`)
}

func (c *computer) downloadsConfig(digest, architecture, config string) {
	c.t.Helper()
	image := fmt.Sprintf(`[{"Digest":%q,"Os":"linux","Architecture":%q,"Config":%s}]`, digest, architecture, config)
	if err := os.WriteFile(filepath.Join(c.home, "image.json"), []byte(image), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

// downloaded returns the images that nori asked Podman to download, in order. After one
// with a tag, nori asks for the same one by its digest, only to give it that name, so that
// one is not here.
func (c *computer) downloaded() []string {
	c.t.Helper()
	var images []string
	before := ""
	for _, asked := range c.askedOfPodman() {
		image, found := strings.CutPrefix(asked, askToDownload+"--quiet --authfile /proc/self/fd/3 ")
		if !found {
			continue
		}
		if repository, _, exact := strings.Cut(image, "@"); !exact || !strings.HasPrefix(before, repository+":") {
			images = append(images, image)
		}
		before = image
	}
	return images
}

// downloads returns how many times nori asked Podman to download an image.
func (c *computer) downloads() int {
	c.t.Helper()
	return len(c.downloaded())
}

// hasImageOf reports whether Podman finds the image that a unit names. It would ask the
// registry for one that it does not find, and no registry answers it in these tests.
func (s systemd) hasImageOf(unit string) bool {
	content, err := s.loadedUnit(unit)
	if err != nil {
		return false
	}
	lines := strings.Split(string(content), "\n")
	i := slices.IndexFunc(lines, func(line string) bool { return strings.HasPrefix(line, "Image=") })
	if i < 0 {
		return false
	}
	repository, digest, _ := strings.Cut(strings.TrimPrefix(lines[i], "Image="), "@")
	names, err := os.ReadFile(filepath.Join((&computer{home: s.home}).folderOfImage(digest), "names"))
	return err == nil && slices.ContainsFunc(strings.Fields(string(names)), func(name string) bool {
		return strings.HasPrefix(name, repository+":") || strings.HasPrefix(name, repository+"@")
	})
}
