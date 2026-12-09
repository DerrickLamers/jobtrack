package textutil

import "testing"

func TestHTMLToText(t *testing.T) {
	got := HTMLToText(`<h3>What you'll do</h3><ul><li>Lead the team</li><li>Own the budget</li></ul><p>Remote &amp; hybrid</p><script>x()</script>`)
	want := "What you'll do\n\n• Lead the team\n• Own the budget\n\nRemote & hybrid"
	if got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
}
