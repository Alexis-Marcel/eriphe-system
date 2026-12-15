package main

// The words of an access's connection, authority, file and grid
// (web_lent_access.go, lent_access_grid.go).

func init() {
	for lang, words := range accessGridStrings {
		for k, v := range words {
			webStrings[lang][k] = v
		}
	}
}

var accessGridStrings = map[string]map[string]string{
	"fr": {
		"lent.connection":        "Jeton d'un compte connecté",
		"lent.connection.none":   "Aucun : un secret fixe",
		"lent.connectionhint":    "Un compte d'un fournisseur (Réglages → Outils → Comptes chez un fournisseur) : un jeton court, tiré de lui à chaque usage, à ton nom. Plus besoin de secret.",
		"lent.grid":              "Ce que chaque catégorie peut faire",
		"lent.gridlead":          "Chaque requête est classée par les classes ci-dessous ; sa catégorie dit si elle passe. Sur accord : la tâche le demande, tu dis oui une fois pour la tâche.",
		"lent.places":            "Lieux à part",
		"lent.placeshint":        "Un lieu par ligne ({place} dans les classes : un namespace, un projet), puis ses catégories qui diffèrent : staging change=free exec=free.",
		"lent.ca":                "Autorité du service",
		"lent.cahint":            "Les certificats PEM d'une autorité privée (celle d'un cluster), en plus de celles du système, pour ces hôtes seulement.",
		"lent.configenv":         "Variable du fichier",
		"lent.config":            "Fichier de configuration",
		"lent.confighint":        "Donné à la tâche, son chemin dans la variable : {{placeholder}}, {{host}} et {{server}} y sont mis. Le jeton n'y est jamais, seulement le jeton de substitution.",
		"lent.classes":           "Classes",
		"lent.classeshint":       "Une par ligne, la première qui correspond classe la requête : méthodes, chemin (* un segment, {place} le lieu, ** la suite), conditions En-tête:valeur ou ?param:valeur, puis la catégorie. Aucune ne correspond : refusée.",
		"lent.presets":           "Partir d'un modèle :",
		"lent.preset.aws":        "AWS",
		"lent.sign":              "Signature",
		"lent.sign.none":         "Aucune : le secret va dans l'en-tête",
		"lent.sign.sigv4":        "AWS (SigV4)",
		"lent.signhint":          "La tâche signe avec un faux identifiant ; Eriphe signe de nouveau chaque requête avec la vraie clé, qui ne quitte jamais Eriphe.",
		"lent.role":              "Rôle à prendre",
		"lent.rolehint":          "Avec un compte connecté : le rôle que ton identité prend (AssumeRoleWithWebIdentity), son ARN. Sans compte : le secret est « id de clé:clé secrète ».",
		"lent.err.role":          "Le rôle ne va pas : avec un compte connecté et une signature AWS, son ARN (arn:aws:iam::123456789012:role/nom).",
		"lent.preset.kubernetes": "Kubernetes",
		"lent.err.ca":            "L'autorité n'est pas un certificat PEM (-----BEGIN CERTIFICATE-----).",
		"lent.err.config":        "Le fichier a besoin de sa propre variable, et de 64 Kio au plus.",
		"lent.err.class":         "Cette classe ne se lit pas : %s",
		"lent.err.rulesclasses":  "Des règles ou des classes, pas les deux : les classes trient chaque requête.",
		"lent.err.grid":          "La catégorie %s vaut free, approval ou never.",
		"lent.err.place":         "« %s » n'est pas un nom de lieu.",
		"lent.err.connection":    "Ce compte n'est plus connecté.",
	},
	"en": {
		"lent.connection":        "Token of a connected account",
		"lent.connection.none":   "None: a fixed secret",
		"lent.connectionhint":    "An account at a provider (Settings → Tools → Accounts at a provider): a short token, minted from it at each use, in your name. No secret needed.",
		"lent.grid":              "What each category may do",
		"lent.gridlead":          "Each request is sorted by the classes below; its category says whether it goes. On approval: the task asks, you say yes once for the task.",
		"lent.places":            "Places apart",
		"lent.placeshint":        "One place per line ({place} in the classes: a namespace, a project), then its categories that differ: staging change=free exec=free.",
		"lent.ca":                "Service's authority",
		"lent.cahint":            "The PEM certificates of a private authority (a cluster's), beside the system's, for these hosts only.",
		"lent.configenv":         "File's variable",
		"lent.config":            "Configuration file",
		"lent.confighint":        "Given to the task, its path in the variable: {{placeholder}}, {{host}} and {{server}} are put in. The token is never in it, only the placeholder.",
		"lent.classes":           "Classes",
		"lent.classeshint":       "One per line, the first that matches sorts the request: methods, path (* one segment, {place} the place, ** the rest), conditions Header:value or ?param:value, then the category. None matches: refused.",
		"lent.presets":           "Start from a preset:",
		"lent.preset.aws":        "AWS",
		"lent.sign":              "Signature",
		"lent.sign.none":         "None: the secret goes in the header",
		"lent.sign.sigv4":        "AWS (SigV4)",
		"lent.signhint":          "The task signs with a fake key id; Eriphe signs each request again with the real key, which never leaves Eriphe.",
		"lent.role":              "Role to take",
		"lent.rolehint":          "With a connected account: the role your identity takes (AssumeRoleWithWebIdentity), its ARN. Without one: the secret is “key id:secret key”.",
		"lent.err.role":          "The role does not fit: with a connected account and an AWS signature, its ARN (arn:aws:iam::123456789012:role/name).",
		"lent.preset.kubernetes": "Kubernetes",
		"lent.err.ca":            "The authority is not a PEM certificate (-----BEGIN CERTIFICATE-----).",
		"lent.err.config":        "The file needs a variable of its own, and at most 64 KiB.",
		"lent.err.class":         "This class does not read: %s",
		"lent.err.rulesclasses":  "Rules or classes, not both: classes sort every request.",
		"lent.err.grid":          "The category %s is free, approval or never.",
		"lent.err.place":         "“%s” is not a place's name.",
		"lent.err.connection":    "This account is no longer connected.",
	},
}
