package burst

import (
	"fmt"
	"strconv"
)

// BurstValues returns the settings of the built-in search as the Burst add-on keeps them, by its setting ids: the
// reverse of ImportBurst. As there, an empty text is left out, so a login that only the other side has stays.
func BurstValues(dir string) map[string]string {
	values, f := map[string]string{}, readFile(dir)
	for _, o := range Options {
		// A GitHub login can't be shared: its refresh token works only once, so the first of the two to renew the
		// login ends it for the other one.
		if o.Group == "Cookie sync" {
			continue
		}
		if v := fmt.Sprint(f.General.Get(o.ID)); v != "" {
			values[o.ID] = v
		}
	}
	for _, st := range List(dir) {
		if st.Unusable != "" {
			continue // not a choice of the user, and Burst may be able to search it
		}
		set := f.Providers[st.ID]
		values["use_"+st.ID] = strconv.FormatBool(st.Enabled)
		values[st.ID+"_contains"] = map[string]string{"": "0", "movies": "1", "shows": "2"}[set.Contains]
		for suffix, text := range map[string]string{"_username": set.Username, "_password": set.Password, "_passkey": set.Passkey, "_alias": set.Alias} {
			if text != "" {
				values[st.ID+suffix] = text
			}
		}
	}
	return values
}
