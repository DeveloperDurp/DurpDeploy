package repository

const (
	ThemeMocha = "mocha"
	ThemeLight = "light"

	UIDensityRelaxed = "relaxed"
	UIDensityCompact = "compact"
)

type UserPreferences struct {
	Theme     string `json:"theme"`
	UIDensity string `json:"ui_density"`
}

func ValidTheme(theme string) bool {
	return theme == ThemeMocha || theme == ThemeLight
}

func ValidUIDensity(density string) bool {
	return density == UIDensityRelaxed || density == UIDensityCompact
}

func NormalizeTheme(theme string) string {
	if ValidTheme(theme) {
		return theme
	}
	return ThemeMocha
}

func NormalizeUIDensity(density string) string {
	if ValidUIDensity(density) {
		return density
	}
	return UIDensityRelaxed
}
