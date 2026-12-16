package audit

import "testing"

func TestRedactTextStripsSecrets(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "bearer token",
			in:   "Authorization: Bearer pc_supersecret12345",
			want: "Authorization: Bearer [REDACTED]",
		},
		{
			name: "password kv",
			in:   "connect host=10.0.0.1 password=mySecret99 user=pi",
			want: "connect host=10.0.0.1 password=[REDACTED] user=pi",
		},
		{
			name: "private key block",
			in:   "prefix -----BEGIN OPENSSH PRIVATE KEY-----\nabc123\n-----END OPENSSH PRIVATE KEY----- suffix",
			want: "prefix [REDACTED_PRIVATE_KEY] suffix",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RedactText(tc.in); got != tc.want {
				t.Fatalf("RedactText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
