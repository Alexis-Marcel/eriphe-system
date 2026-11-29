package nodefile

import (
	"path"
	"regexp"
	"strings"
)

// A node may carry one file (format 5): an image, a PDF, a text, a
// recording, a video. Its bytes are not in the node's file nor in the
// repository: they are in the nodes' files (nodestore's bytes.go), under
// their content address, and the front matter names them, written by code
// only:
//
//	file: <sha256>.<ext>
//	file_type: <media type>
//	file_size: <bytes>
//
// Replacing the file writes another name: the node's history keeps the
// names it carried, and the files are never deleted. Notes link a file
// node as any node, [[Title]], and show it with ![[Title]].

// FileFormat is the first format whose nodes may carry a file.
const FileFormat = 5

// FileExts are the extensions a node's file may have, with the media
// type each is stored as.
var FileExts = []string{"png", "jpg", "gif", "webp", "pdf", "txt", "md", "mp3", "m4a", "wav", "ogg", "mp4", "webm", "mov"}

var fileTypes = map[string]string{
	"png": "image/png", "jpg": "image/jpeg", "gif": "image/gif", "webp": "image/webp",
	"pdf": "application/pdf", "txt": "text/plain", "md": "text/markdown",
	"mp3": "audio/mpeg", "m4a": "audio/mp4", "wav": "audio/wav", "ogg": "audio/ogg",
	"mp4": "video/mp4", "webm": "video/webm", "mov": "video/quicktime",
}

// fileName is a stored file's name: its SHA-256 in hex, its extension.
var fileName = regexp.MustCompile(`^[0-9a-f]{64}\.(` + strings.Join(FileExts, "|") + `)$`)

// ValidFileName tells whether name is a stored file's name.
func ValidFileName(name string) bool { return fileName.MatchString(name) }

// FileType is the media type of a stored file, from its name's extension;
// "" for a name that is not one.
func FileType(name string) string {
	if !ValidFileName(name) {
		return ""
	}
	return fileTypes[strings.TrimPrefix(path.Ext(name), ".")]
}

// FileKind is what a file is, from its media type: image, pdf, audio,
// video or text.
func FileKind(mediaType string) string {
	switch {
	case strings.HasPrefix(mediaType, "image/"):
		return "image"
	case mediaType == "application/pdf":
		return "pdf"
	case strings.HasPrefix(mediaType, "audio/"):
		return "audio"
	case strings.HasPrefix(mediaType, "video/"):
		return "video"
	}
	return "text"
}
