package staticanalysis

import (
	"strings"
	"testing"
)

func TestPublicationRegressionLiteralSemantics(t *testing.T) {

	t.Run("Boolean format does not transfer String parameter", func(t *testing.T) {
		const pre = `class LocalTest {
    @ParameterizedTest
    @ValueSource(strings = {"bent-glyph", "split-glyph"})
    void check(String value) {
        mvc.perform(post(ROUTE).content(body(value)))
          .andExpect(status().isBadRequest());
    }
    String body(String value) { return "{sample:%b}".formatted(value); }
  }`
		post := strings.Replace(pre, ".andExpect(status().isBadRequest());", `.andExpect(status().isBadRequest())
          .andExpect(content().string(not(containsString("bent-glyph"))));`, 1)
		other := `class Helper { String a = "bent-glyph"; }`
		assertNoLiteralPublication(t, map[string]string{"Helper.java": other, "LocalTest.java": pre}, map[string]string{"Helper.java": other, "LocalTest.java": post})
	})
	t.Run("delivery DTO mistaken for structured errors", func(t *testing.T) {
		const pre = `class Sender {
    private final Receipt cached = new Receipt(Status.DELIVERED, Mode.EMAIL, Map.of("tag", "cached-delivery"));
    Receipt first() {
       return new Receipt(Status.DELIVERED, Mode.EMAIL, Map.of("tag", "valid-delivery"));
    }
    Receipt second() {
       return new Receipt(Status.DELIVERED, Mode.EMAIL, Map.of("tag", "other-delivery"));
    }
  }`
		post := strings.Replace(pre, `"other-delivery"`, `"valid-delivery"`, 1)
		other := `class Warehouse { String tag = "valid-delivery"; }`
		assertNoLiteralPublication(t, map[string]string{"Sender.java": pre, "Warehouse.java": other}, map[string]string{"Sender.java": post, "Warehouse.java": other})
	})
}
