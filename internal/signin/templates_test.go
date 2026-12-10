package signin

import (
	"testing"

	"github.com/PeterBooker/kazari/internal/theme/themetest"
)

// The theme's script shows a failure's message while the focus stays on the button that was
// pressed, so only an alert is read out.
func TestScriptErrorsAreAlerts(t *testing.T) {
	silent, err := themetest.Unannounced(templateFS)
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range silent {
		t.Errorf(`%s is shown by the theme's script after a failure, and has no role="alert"`, tag)
	}
}
