package trakt

import "time"

//go:generate go tool msgp -o msgp.go -io=false -tests=false
//msgp:tag json
//msgp:limit arrays:100000 maps:100000
//msgp:tuple Airs CalendarMovie CalendarShow Code Episode HistoryResponseStats IDs List ListContainer ListItem Movie Object Pagination PausedEpisode PausedMovie ProgressShow Season Show Token UserSettings WatchedEpisode WatchedMovie WatchedProgress WatchedProgressShow WatchedSeason WatchedShow
//msgp:timezone utc

// Object ...
type Object struct {
	Title     string    `json:"title"`
	Year      int       `json:"year"`
	IDs       *IDs      `json:"ids"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Movie ...
type Movie struct {
	Object

	Certification string   `json:"certification"`
	Genres        []string `json:"genres"`
	Language      string   `json:"language"`
	Overview      string   `json:"overview"`
	Rating        float32  `json:"rating"`
	Released      string   `json:"released"`
	Runtime       int      `json:"runtime"`
	TagLine       string   `json:"tagline"`
	Trailer       string   `json:"trailer"`
	Translations  []string `json:"available_translations"`
	URL           string   `json:"homepage"`
	Votes         int      `json:"votes"`
}

// Show ...
type Show struct {
	Object

	AiredEpisodes int      `json:"aired_episodes"`
	Airs          *Airs    `json:"airs"`
	Certification string   `json:"certification"`
	Country       string   `json:"country"`
	FirstAired    string   `json:"first_aired"`
	Genres        []string `json:"genres"`
	Language      string   `json:"language"`
	Network       string   `json:"network"`
	Overview      string   `json:"overview"`
	Rating        float32  `json:"rating"`
	Runtime       int      `json:"runtime"`
	TagLine       string   `json:"tagline"`
	Status        string   `json:"status"`
	Trailer       string   `json:"trailer"`
	Translations  []string `json:"available_translations"`
	URL           string   `json:"homepage"`
	Votes         int      `json:"votes"`
}

// Season ...
type Season struct {
	// Show          *Show   `json:"-"`
	AiredEpisodes int     `json:"aired_episodes"`
	EpisodeCount  int     `json:"episode_count"`
	FirstAired    string  `json:"first_aired"`
	Network       string  `json:"network"`
	Number        int     `json:"number"`
	Overview      string  `json:"overview"`
	Rating        float32 `json:"rating"`
	Votes         int     `json:"votes"`

	Episodes []*Episode `json:"episodes"`
	IDs      *IDs       `json:"ids"`
}

// Episode ...
type Episode struct {
	// Show          *Show       `json:"-"`
	// Season        *ShowSeason `json:"-"`
	Absolute     int      `json:"number_abs"`
	FirstAired   string   `json:"first_aired"`
	Number       int      `json:"number"`
	Overview     string   `json:"overview"`
	Season       int      `json:"season"`
	Title        string   `json:"title"`
	Translations []string `json:"available_translations"`

	Runtime int     `json:"runtime"`
	Rating  float32 `json:"rating"`
	Votes   int     `json:"votes"`

	IDs *IDs `json:"ids"`
}

// Airs ...
type Airs struct {
	Day      string `json:"day"`
	Time     string `json:"time"`
	Timezone string `json:"timezone"`
}

// IDs ...
type IDs struct {
	Trakt  int    `json:"trakt"`
	IMDB   string `json:"imdb"`
	TMDB   int    `json:"tmdb"`
	TVDB   int    `json:"tvdb"`
	TVRage int    `json:"tvrage"`
	Slug   string `json:"slug"`
}

// Code ...
type Code struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURL string `json:"verification_url"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

// Token ...
type Token struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
}

// ListContainer ...
type ListContainer struct {
	LikeCount    int       `json:"like_count"`
	CommentCount int       `json:"comment_count"`
	LikedAt      time.Time `json:"liked_at"`
	Type         string    `json:"type"`
	List         *List     `json:"list"`
}

// List ...
type List struct {
	Name           string    `json:"name"`
	Description    string    `json:"description"`
	Privacy        string    `json:"privacy"`
	Type           string    `json:"type"`
	DisplayNumbers bool      `json:"display_numbers"`
	AllowComments  bool      `json:"allow_comments"`
	SortBy         string    `json:"sort_by"`
	SortHow        string    `json:"sort_how"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	ItemCount      int       `json:"item_count"`
	CommentCount   int       `json:"comment_count"`
	Likes          int       `json:"likes"`
	IDs            *IDs      `json:"IDs"`
	User           *User     `json:"User"`
}

// ListItem is an entry of a chart, watchlist, collection, user list or hidden list: a movie or show, with the dates that list has.
type ListItem struct {
	ListedAt        time.Time `json:"listed_at"`
	CollectedAt     time.Time `json:"collected_at"`      // movies
	LastCollectedAt time.Time `json:"last_collected_at"` // shows
	Movie           *Movie    `json:"movie"`
	Show            *Show     `json:"show"`
}

// CalendarShow ...
type CalendarShow struct {
	FirstAired string   `json:"first_aired"`
	Episode    *Episode `json:"episode"`
	Show       *Show    `json:"show"`
}

// CalendarMovie ...
type CalendarMovie struct {
	Released string `json:"released"`
	Movie    *Movie `json:"movie"`
}

// User ...
type User struct {
	Username string `json:"username"`
	Private  bool   `json:"private"`
	Name     string `json:"name"`
	Vip      bool   `json:"vip"`
	VipEp    bool   `json:"vip_ep"`
	Ids      struct {
		Slug string `json:"slug"`
	} `json:"ids"`
}

// UserSettings ...
type UserSettings struct {
	User    User     `json:"user"`
	Account struct{} `json:"account"`
}

// PausedMovie represents paused movie
type PausedMovie struct {
	Progress float64   `json:"progress"`
	PausedAt time.Time `json:"paused_at"`
	ID       int       `json:"id"`
	Type     string    `json:"type"`
	Movie    *Movie    `json:"movie"`
}

// PausedEpisode represents paused episode with show information
type PausedEpisode struct {
	Progress float64   `json:"progress"`
	PausedAt time.Time `json:"paused_at"`
	ID       int       `json:"id"`
	Type     string    `json:"type"`
	Episode  *Episode  `json:"episode"`
	Show     *Show     `json:"show"`
}

// WatchedMovie ...
type WatchedMovie struct {
	Plays         int       `json:"plays"`
	LastWatchedAt time.Time `json:"last_watched_at"`
	Movie         *Movie    `json:"movie"`
}

// WatchedShow ...
type WatchedShow struct {
	Plays         int `json:"plays"`
	Watched       bool
	LastWatchedAt time.Time        `json:"last_watched_at"`
	Show          *Show            `json:"show"`
	Seasons       []*WatchedSeason `json:"seasons"`
}

// WatchedSeason ...
type WatchedSeason struct {
	Plays    int               `json:"plays"`
	Number   int               `json:"number"`
	Episodes []*WatchedEpisode `json:"episodes"`
}

// WatchedEpisode ...
type WatchedEpisode struct {
	Number        int       `json:"number"`
	Plays         int       `json:"plays"`
	LastWatchedAt time.Time `json:"last_watched_at"`
}

// WatchedProgressShow is a show and how far it is watched.
type WatchedProgressShow struct {
	Show     *Show            `json:"show"`
	Progress *WatchedProgress `json:"progress"`
}

// WatchedProgress has only what is used, as all shows are cached together.
type WatchedProgress struct {
	LastWatchedAt time.Time `json:"last_watched_at"`
	NextEpisode   *Episode  `json:"next_episode"`
}

// ProgressShow ...
type ProgressShow struct {
	Episode *Episode `json:"episode"`
	Show    *Show    `json:"show"`
}

// Pagination ...
type Pagination struct {
	ItemCount int `json:"x_pagination_item_count"`
	Limit     int `json:"x_pagination_limit"`
	Page      int `json:"x_pagination_page"`
	PageCount int `json:"x_pagination_page_count"`
}

// UserActivities is a structure, returned by sync/last_activities
type UserActivities struct {
	All    time.Time `json:"all"`
	Movies struct {
		WatchedAt     time.Time `json:"watched_at"`
		CollectedAt   time.Time `json:"collected_at"`
		RatedAt       time.Time `json:"rated_at"`
		WatchlistedAt time.Time `json:"watchlisted_at"`
		FavoritedAt   time.Time `json:"favorited_at"`
		CommentedAt   time.Time `json:"commented_at"`
		PausedAt      time.Time `json:"paused_at"`
		HiddenAt      time.Time `json:"hidden_at"`
	} `json:"movies"`
	Episodes struct {
		WatchedAt     time.Time `json:"watched_at"`
		CollectedAt   time.Time `json:"collected_at"`
		RatedAt       time.Time `json:"rated_at"`
		WatchlistedAt time.Time `json:"watchlisted_at"`
		CommentedAt   time.Time `json:"commented_at"`
		PausedAt      time.Time `json:"paused_at"`
	} `json:"episodes"`
	Shows struct {
		RatedAt       time.Time `json:"rated_at"`
		WatchlistedAt time.Time `json:"watchlisted_at"`
		FavoritedAt   time.Time `json:"favorited_at"`
		CommentedAt   time.Time `json:"commented_at"`
		HiddenAt      time.Time `json:"hidden_at"`
	} `json:"shows"`
	Seasons struct {
		RatedAt       time.Time `json:"rated_at"`
		WatchlistedAt time.Time `json:"watchlisted_at"`
		CommentedAt   time.Time `json:"commented_at"`
		HiddenAt      time.Time `json:"hidden_at"`
	} `json:"seasons"`
	Comments struct {
		LikedAt   time.Time `json:"liked_at"`
		BlockedAt time.Time `json:"blocked_at"`
	} `json:"comments"`
	Lists struct {
		LikedAt     time.Time `json:"liked_at"`
		UpdatedAt   time.Time `json:"updated_at"`
		CommentedAt time.Time `json:"commented_at"`
	} `json:"lists"`
	Watchlist struct {
		UpdatedAt time.Time `json:"updated_at"`
	} `json:"watchlist"`
	Favorites struct {
		UpdatedAt time.Time `json:"updated_at"`
	} `json:"favorites"`
	Account struct {
		SettingsAt  time.Time `json:"settings_at"`
		FollowedAt  time.Time `json:"followed_at"`
		FollowingAt time.Time `json:"following_at"`
		PendingAt   time.Time `json:"pending_at"`
		RequestedAt time.Time `json:"requested_at"`
	} `json:"account"`
	SavedFilters struct {
		UpdatedAt time.Time `json:"updated_at"`
	} `json:"saved_filters"`
	Notes struct {
		UpdatedAt time.Time `json:"updated_at"`
	} `json:"notes"`
}

// HistoryResponseStats refrects stats for each action type
type HistoryResponseStats struct {
	Movies   int `json:"movies"`
	Episodes int `json:"episodes"`
}

// HistoryResponse reflects response from History remove
type HistoryResponse struct {
	Added    HistoryResponseStats `json:"added"`
	Deleted  HistoryResponseStats `json:"deleted"`
	NotFound struct {
		Movies []struct {
			IDs *IDs `json:"IDs"`
		} `json:"movies"`
		Shows []struct {
			IDs *IDs `json:"IDs"`
		} `json:"shows"`
		Seasons []struct {
			IDs *IDs `json:"IDs"`
		} `json:"seasons"`
		Episodes []struct {
			IDs *IDs `json:"IDs"`
		} `json:"episodes"`
		Ids []int `json:"ids"`
	} `json:"not_found"`
}
