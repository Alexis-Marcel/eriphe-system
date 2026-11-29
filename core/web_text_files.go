package main

// The words of a message's files (web_files.go, message_files.go).

func init() {
	for lang, words := range fileStrings {
		for k, v := range words {
			webStrings[lang][k] = v
		}
	}
}

var fileStrings = map[string]map[string]string{
	"fr": {
		"chat.file.toobig":      "« %s » dépasse 20 Mo.",
		"chat.file.toomuch":     "Ces fichiers sont trop lourds pour un seul message.",
		"chat.file.many":        "Cinq fichiers au plus par message.",
		"chat.file.empty":       "« %s » est vide.",
		"chat.file.type":        "« %s » n'est pas pris en charge : une image (PNG, JPEG, GIF, WebP), un PDF, un texte (.txt, .md, .csv), un son (MP3, M4A, WAV, OGG) ou une vidéo (MP4, WebM, MOV).",
		"chat.file.nograph":     "Le graphe n'est pas ouvert : les fichiers ne peuvent pas être gardés.",
		"file.untitled":         "fichier",
		"file.description.sent": "fichier envoyé par %s",
	},
	"en": {
		"chat.file.toobig":      "“%s” is over 20 MB.",
		"chat.file.toomuch":     "These files are too large for one message.",
		"chat.file.many":        "Five files at most per message.",
		"chat.file.empty":       "“%s” is empty.",
		"chat.file.type":        "“%s” is not supported: an image (PNG, JPEG, GIF, WebP), a PDF, a text (.txt, .md, .csv), a sound (MP3, M4A, WAV, OGG) or a video (MP4, WebM, MOV).",
		"chat.file.nograph":     "The graph is not open: the files cannot be kept.",
		"file.untitled":         "file",
		"file.description.sent": "file sent by %s",
	},
}
