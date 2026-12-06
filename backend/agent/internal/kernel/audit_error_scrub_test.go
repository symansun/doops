package kernel

import "testing"

func TestScrubURLCredentialsBoundary(t *testing.T) {
	for _, test := range []struct {
		name string
		in   string
		want string
	}{
		{
			name: "drops userinfo query and fragment",
			in:   `Get "https://user:pw-canary@host:8443/a/b?token=token-canary#f": refused`,
			want: `Get "https://host:8443/a/b": refused`,
		},
		{
			name: "keeps non-url bytes",
			in:   "prefix\tpostgres://u:PASSWORD@db:5432/app?q=1\n中文",
			want: "prefix\tpostgres://db:5432/app\n中文",
		},
		{
			name: "fails closed on malformed path",
			in:   `Get "http://host:8443/a/%zz?token=token-canary": refused`,
			want: `Get "<unparsable-url>": refused`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := ScrubURLCredentials(test.in); got != test.want {
				t.Fatalf("ScrubURLCredentials(%q) = %q, want %q", test.in, got, test.want)
			}
		})
	}
}
