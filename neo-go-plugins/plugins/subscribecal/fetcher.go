package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	defaultBangumiAPIBase = "https://api.bgm.tv"
	defaultTMDBAPIBase    = "https://api.themoviedb.org/3"
)

// fetchJSON prefers host /host/v1/net/fetch (reusing host proxy and SSRF guard) when available,
// falling back to direct HTTP if host returns unavailable or in standalone unit tests.
func (p *SubscribeCalPlugin) fetchExternalJSON(ctx context.Context, targetURL string, useProxy bool, dst any) (int, error) {
	if p.host != nil && p.useHostNetFetch {
		res, err := p.host.NetFetch(ctx, pluginsdk.NetFetchRequest{
			Method:         http.MethodGet,
			URL:            targetURL,
			Headers:        map[string]string{"User-Agent": "MoviePilot-SubscribeCal/2.3", "Accept": "application/json"},
			UseProxy:       useProxy,
			TimeoutSeconds: 18,
		})
		if err == nil && res != nil {
			if res.StatusCode == http.StatusOK && res.Body != "" {
				if uerr := json.Unmarshal([]byte(res.Body), dst); uerr != nil {
					return res.StatusCode, uerr
				}
			}
			return res.StatusCode, nil
		}
		// Fall through to direct HTTP only when net/fetch gateway is unavailable
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "MoviePilot-SubscribeCal/2.3")
	cli := p.httpClient
	if cli == nil {
		cli = &http.Client{Timeout: 18 * time.Second}
	}
	resp, err := cli.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	if resp.StatusCode == http.StatusOK && len(raw) > 0 {
		if uerr := json.Unmarshal(raw, dst); uerr != nil {
			return resp.StatusCode, uerr
		}
	}
	return resp.StatusCode, nil
}

func isTVType(mediaType string) bool {
	t := strings.ToLower(strings.TrimSpace(mediaType))
	return t == "电视剧" || t == "tv" || t == "series"
}

func (p *SubscribeCalPlugin) fetchSubCalendarInfo(ctx context.Context, sub pluginsdk.SubscribeItem) ([]CalendarInfo, string) {
	// 1. TMDB ID present
	if sub.TMDBID > 0 {
		p.mu.RLock()
		tmdbKey := p.tmdbAPIKey
		p.mu.RUnlock()

		if tmdbKey != "" {
			items, err := p.fetchTMDBv3(ctx, sub, tmdbKey)
			if err == nil && len(items) > 0 {
				return items, "tmdb_v3"
			}
		}

		// If Bangumi ID is also attached, Bangumi gives exact episode air dates without any key.
		if sub.BangumiID > 0 {
			if items, err := p.fetchBangumi(ctx, sub); err == nil && len(items) > 0 {
				return items, "bangumi"
			}
		}

		// Fallback to host /host/v1/metadata/tmdb/{movie|tv}/{id} (reuses host TMDB cache/proxy, zero key required).
		if p.host != nil {
			mtype := "movie"
			if isTVType(sub.Type) {
				mtype = "tv"
			}
			meta, err := p.host.GetTMDBMetadata(ctx, mtype, sub.TMDBID, "zh-CN")
			if err == nil && meta != nil {
				if !isTVType(sub.Type) {
					// Host TMDBMetadataResponse only exposes Year (not exact month/day release_date).
					if y := strings.TrimSpace(meta.Year); len(y) == 4 {
						return []CalendarInfo{}, "host_tmdb_no_date"
					}
				}
				return []CalendarInfo{}, "host_tmdb_no_date"
			}
		}
		return nil, "tmdb_missing_key"
	}

	// 2. Bangumi-only subscription (zero API key required!)
	if sub.BangumiID > 0 {
		items, err := p.fetchBangumi(ctx, sub)
		if err == nil && len(items) > 0 {
			return items, "bangumi"
		}
		return nil, "bangumi_empty"
	}

	return nil, "no_media_id"
}

func (p *SubscribeCalPlugin) fetchTMDBv3(ctx context.Context, sub pluginsdk.SubscribeItem, apiKey string) ([]CalendarInfo, error) {
	base := strings.TrimRight(p.tmdbAPIBase, "/")
	if isTVType(sub.Type) {
		seasonNum := 1
		if sub.Season != nil && *sub.Season >= 0 {
			seasonNum = *sub.Season
		}
		// Try episode group first when specified
		if strings.TrimSpace(sub.EpisodeGroup) != "" {
			u := fmt.Sprintf("%s/tv/episode_group/%s?api_key=%s&language=zh-CN",
				base, url.PathEscape(strings.TrimSpace(sub.EpisodeGroup)), url.QueryEscape(apiKey))
			var grp struct {
				Groups []struct {
					Order    int `json:"order"`
					Episodes []struct {
						ID            int    `json:"id"`
						AirDate       string `json:"air_date"`
						EpisodeNumber int    `json:"episode_number"`
						Order         int    `json:"order"`
						Name          string `json:"name"`
						Overview      string `json:"overview"`
						Runtime       int    `json:"runtime"`
					} `json:"episodes"`
				} `json:"groups"`
			}
			status, err := p.fetchExternalJSON(ctx, u, true, &grp)
			if err == nil && status == http.StatusOK && len(grp.Groups) > 0 {
				var out []CalendarInfo
				for _, g := range grp.Groups {
					if g.Order != seasonNum && len(grp.Groups) > 1 {
						continue
					}
					for i, ep := range g.Episodes {
						if ep.AirDate == "" {
							continue
						}
						sCopy := seasonNum
						epNum := ep.Order + 1
						if ep.Order == 0 && i > 0 {
							epNum = i + 1
						}
						epCopy := epNum
						out = append(out, CalendarInfo{
							ID:            strconv.Itoa(ep.ID),
							AirDate:       ep.AirDate,
							EpisodeNumber: &epCopy,
							SeasonNumber:  &sCopy,
							Name:          ep.Name,
							Overview:      ep.Overview,
							Runtime:       ep.Runtime,
							Source:        "tmdb_v3",
						})
					}
				}
				if len(out) > 0 {
					return out, nil
				}
			}
		}

		u := fmt.Sprintf("%s/tv/%d/season/%d?api_key=%s&language=zh-CN",
			base, sub.TMDBID, seasonNum, url.QueryEscape(apiKey))
		var seasonResp struct {
			Episodes []struct {
				ID            int    `json:"id"`
				AirDate       string `json:"air_date"`
				EpisodeNumber int    `json:"episode_number"`
				SeasonNumber  int    `json:"season_number"`
				EpisodeType   string `json:"episode_type"`
				Name          string `json:"name"`
				Overview      string `json:"overview"`
				Runtime       int    `json:"runtime"`
			} `json:"episodes"`
		}
		status, err := p.fetchExternalJSON(ctx, u, true, &seasonResp)
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			return nil, fmt.Errorf("TMDB HTTP %d", status)
		}
		out := make([]CalendarInfo, 0, len(seasonResp.Episodes))
		for _, ep := range seasonResp.Episodes {
			epCopy := ep.EpisodeNumber
			sCopy := ep.SeasonNumber
			if sCopy == 0 {
				sCopy = seasonNum
			}
			out = append(out, CalendarInfo{
				ID:            strconv.Itoa(ep.ID),
				AirDate:       ep.AirDate,
				EpisodeNumber: &epCopy,
				SeasonNumber:  &sCopy,
				EpisodeType:   ep.EpisodeType,
				Name:          ep.Name,
				Overview:      ep.Overview,
				Runtime:       ep.Runtime,
				Source:        "tmdb_v3",
			})
		}
		return out, nil
	}

	u := fmt.Sprintf("%s/movie/%d?api_key=%s&language=zh-CN",
		base, sub.TMDBID, url.QueryEscape(apiKey))
	var movieResp struct {
		ID          int    `json:"id"`
		Title       string `json:"title"`
		ReleaseDate string `json:"release_date"`
		Overview    string `json:"overview"`
		Runtime     int    `json:"runtime"`
	}
	status, err := p.fetchExternalJSON(ctx, u, true, &movieResp)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK || movieResp.ReleaseDate == "" {
		return nil, fmt.Errorf("TMDB movie HTTP %d", status)
	}
	return []CalendarInfo{{
		ID:       strconv.Itoa(movieResp.ID),
		AirDate:  movieResp.ReleaseDate,
		Title:    movieResp.Title,
		Overview: movieResp.Overview,
		Runtime:  movieResp.Runtime,
		Source:   "tmdb_v3",
	}}, nil
}

func (p *SubscribeCalPlugin) fetchBangumi(ctx context.Context, sub pluginsdk.SubscribeItem) ([]CalendarInfo, error) {
	base := strings.TrimRight(p.bangumiAPIBase, "/")
	if !isTVType(sub.Type) {
		u := fmt.Sprintf("%s/v0/subjects/%d", base, sub.BangumiID)
		var subject struct {
			ID      int    `json:"id"`
			Date    string `json:"date"`
			Name    string `json:"name"`
			NameCN  string `json:"name_cn"`
			Summary string `json:"summary"`
		}
		status, err := p.fetchExternalJSON(ctx, u, false, &subject)
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK || subject.Date == "" {
			return nil, fmt.Errorf("Bangumi HTTP %d", status)
		}
		title := subject.NameCN
		if title == "" {
			title = subject.Name
		}
		return []CalendarInfo{{
			ID:       fmt.Sprintf("bgm%d", sub.BangumiID),
			AirDate:  subject.Date,
			Title:    title,
			Overview: subject.Summary,
			Source:   "bangumi",
		}}, nil
	}

	var out []CalendarInfo
	offset := 0
	const limit = 100
	for {
		u := fmt.Sprintf("%s/v0/episodes?subject_id=%d&type=0&limit=%d&offset=%d", base, sub.BangumiID, limit, offset)
		var page struct {
			Total int `json:"total"`
			Data  []struct {
				ID              int     `json:"id"`
				AirDate         string  `json:"airdate"`
				EP              float64 `json:"ep"`
				Sort            float64 `json:"sort"`
				Name            string  `json:"name"`
				NameCN          string  `json:"name_cn"`
				Desc            string  `json:"desc"`
				DurationSeconds int     `json:"duration_seconds"`
			} `json:"data"`
		}
		status, err := p.fetchExternalJSON(ctx, u, false, &page)
		if err != nil {
			return out, err
		}
		if status != http.StatusOK || len(page.Data) == 0 {
			break
		}
		for _, item := range page.Data {
			epFloat := item.EP
			if epFloat <= 0 {
				epFloat = item.Sort
			}
			epNum := int(epFloat)
			if epNum <= 0 {
				continue
			}
			name := item.NameCN
			if name == "" {
				name = item.Name
			}
			runtime := 0
			if item.DurationSeconds > 0 {
				runtime = (item.DurationSeconds + 30) / 60
			}
			epCopy := epNum
			var sPtr *int
			if sub.Season != nil {
				sc := *sub.Season
				sPtr = &sc
			}
			out = append(out, CalendarInfo{
				ID:            fmt.Sprintf("bgm%d", item.ID),
				AirDate:       item.AirDate,
				EpisodeNumber: &epCopy,
				SeasonNumber:  sPtr,
				Name:          name,
				Overview:      item.Desc,
				Runtime:       runtime,
				Source:        "bangumi",
			})
		}
		offset += limit
		if offset >= page.Total {
			break
		}
	}
	return out, nil
}
