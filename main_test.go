package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"

	pluginv1 "github.com/prairie-server/prairie-plugin-sdk/pkg/pluginproto/prairie/plugin/v1"
	pluginsdkruntime "github.com/prairie-server/prairie-plugin-sdk/pkg/pluginsdk/runtime"

	"github.com/prairie-server/prairie-plugin-metadata-tvdb/metadata"
	"github.com/prairie-server/prairie-plugin-metadata-tvdb/models"
	"github.com/prairie-server/prairie-plugin-metadata-tvdb/provider"
)

func TestResolveImageURL(t *testing.T) {
	ms := &metadataServer{}
	tests := []struct {
		name, path, variant, want string
	}{
		{"poster card", "banners/posters/81189-10.jpg", "card", "https://artworks.thetvdb.com/banners/posters/81189-10_t.jpg"},
		{"poster featured", "banners/posters/81189-10.jpg", "featured", "https://artworks.thetvdb.com/banners/posters/81189-10.jpg"},
		{"poster original", "banners/posters/81189-10.jpg", "original", "https://artworks.thetvdb.com/banners/posters/81189-10.jpg"},
		{"empty variant", "banners/posters/81189-10.jpg", "", "https://artworks.thetvdb.com/banners/posters/81189-10.jpg"},
		{"backdrop card", "banners/fanart/81189-5.jpg", "card", "https://artworks.thetvdb.com/banners/fanart/81189-5_t.jpg"},
		{"empty path", "", "card", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := ms.ResolveImageURL(context.Background(), &pluginv1.ResolveImageURLRequest{
				Path: tt.path, Variant: tt.variant,
			})
			if err != nil {
				t.Fatalf("error = %v", err)
			}
			if resp.GetUrl() != tt.want {
				t.Fatalf("got %q, want %q", resp.GetUrl(), tt.want)
			}
		})
	}
}

func TestImageRequestFromProtoPreservesSpecialsPresence(t *testing.T) {
	specials := int32(0)
	got := imageRequestFromProto(&pluginv1.GetImagesRequest{
		ProviderId:   "99",
		ItemType:     "series",
		Language:     "fr",
		SeasonNumber: &specials,
	}, "tvdb")
	if got.SeasonNumber == nil || *got.SeasonNumber != 0 {
		t.Fatalf("SeasonNumber = %v, want present Specials value 0", got.SeasonNumber)
	}
	if got.ProviderIDs["tvdb"] != "99" || got.ContentType != "series" || got.Language != "fr" {
		t.Fatalf("image request = %#v", got)
	}
	if absent := imageRequestFromProto(&pluginv1.GetImagesRequest{}, "tvdb"); absent.SeasonNumber != nil {
		t.Fatalf("absent season number mapped as %v", absent.SeasonNumber)
	}
}

func TestImageRecordMetadataIncludesArtworkTextSignal(t *testing.T) {
	includesText := false
	md := imageRecordMetadata(metadata.RemoteImage{
		Rating:       8.5,
		IncludesText: &includesText,
	})
	if md == nil {
		t.Fatal("imageRecordMetadata() = nil")
	}
	if got := md.GetFields()["rating"].GetNumberValue(); got != 8.5 {
		t.Fatalf("rating = %v, want 8.5", got)
	}
	includesTextField, ok := md.GetFields()["includes_text"]
	if !ok {
		t.Fatal("includes_text metadata is missing")
	}
	if includesTextField.GetBoolValue() {
		t.Fatal("includes_text = true, want false")
	}
}

func TestMetadataServerConfigure_NoOp(t *testing.T) {
	server := &metadataServer{provider: provider.NewProvider()}

	err := server.configure(context.Background(), nil)
	if err != nil {
		t.Fatalf("configure() returned error: %v", err)
	}

	p, err := server.providerForRequest()
	if err != nil {
		t.Fatalf("providerForRequest() returned error: %v", err)
	}
	if p == nil {
		t.Fatal("expected provider to be available")
	}
}

func TestApiKeyFromConfig(t *testing.T) {
	if got := apiKeyFromConfig(nil); got != "" {
		t.Fatalf("nil config = %q, want empty", got)
	}

	otherValue := mustStruct(t, map[string]any{"value": "ignored"})
	if got := apiKeyFromConfig([]*pluginv1.ConfigEntry{{
		Key:   "other",
		Value: otherValue,
	}}); got != "" {
		t.Fatalf("non-api_key entry = %q, want empty", got)
	}

	apiKeyValue := mustStruct(t, map[string]any{"value": "  configured-key  "})
	if got := apiKeyFromConfig([]*pluginv1.ConfigEntry{{
		Key:   "api_key",
		Value: apiKeyValue,
	}}); got != "configured-key" {
		t.Fatalf("api_key value = %q, want configured-key", got)
	}

	badTypeValue := mustStruct(t, map[string]any{"value": 123})
	if got := apiKeyFromConfig([]*pluginv1.ConfigEntry{{
		Key:   "api_key",
		Value: badTypeValue,
	}}); got != "" {
		t.Fatalf("non-string value = %q, want empty", got)
	}
}

func TestMetadataServerConfigure_ApiKey(t *testing.T) {
	var loginKeys []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/login":
			body, _ := io.ReadAll(r.Body)
			var payload map[string]string
			_ = json.Unmarshal(body, &payload)
			loginKeys = append(loginKeys, payload["apikey"])
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"token": "t"}})
		case r.URL.Path == "/search":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": []any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := provider.NewClient("old-key", 1000)
	rs := &metadataServer{provider: provider.NewProviderWithClient(client)}

	apiKeyValue := mustStruct(t, map[string]any{"value": "from-config"})
	err := rs.configure(context.Background(), []*pluginv1.ConfigEntry{{
		Key:   "api_key",
		Value: apiKeyValue,
	}})
	if err != nil {
		t.Fatalf("configure() error = %v", err)
	}
	// Configure resets the transport to direct TVDB (no metadata proxy), so
	// point the client at the test server afterwards.
	client.SetBaseURL(server.URL)

	_, err = rs.provider.Search(context.Background(), metadata.SearchQuery{
		Title:       "x",
		ContentType: "series",
	})
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if len(loginKeys) != 1 || loginKeys[0] != "from-config" {
		t.Fatalf("login keys = %v, want [from-config]", loginKeys)
	}
}

func TestMetadataServerConfigure_NilRequestAndProvider(t *testing.T) {
	rs := &metadataServer{provider: provider.NewProvider()}
	if err := rs.configure(context.Background(), nil); err != nil {
		t.Fatalf("nil request error = %v", err)
	}

	nilProvider := &metadataServer{}
	if err := nilProvider.configure(context.Background(), nil); err != nil {
		t.Fatalf("nil provider error = %v", err)
	}
}

func metadataProxyEntry(t *testing.T, values map[string]any) *pluginv1.ConfigEntry {
	t.Helper()
	value, err := structpb.NewStruct(values)
	if err != nil {
		t.Fatalf("structpb.NewStruct: %v", err)
	}
	return &pluginv1.ConfigEntry{Key: "metadata_proxy", Value: value}
}

func TestMetadataProxyURLFromConfig(t *testing.T) {
	tests := []struct {
		name    string
		entries []*pluginv1.ConfigEntry
		want    string
	}{
		{"no config", nil, ""},
		{"enabled with url", []*pluginv1.ConfigEntry{metadataProxyEntry(t, map[string]any{"enabled": true, "url": " https://proxy.example/ "})}, "https://proxy.example/"},
		{"enabled without url", []*pluginv1.ConfigEntry{metadataProxyEntry(t, map[string]any{"enabled": true})}, defaultMetadataProxyURL},
		{"enabled with blank url", []*pluginv1.ConfigEntry{metadataProxyEntry(t, map[string]any{"enabled": true, "url": "  "})}, defaultMetadataProxyURL},
		{"disabled", []*pluginv1.ConfigEntry{metadataProxyEntry(t, map[string]any{"enabled": false, "url": "https://proxy.example"})}, ""},
		{"other keys ignored", []*pluginv1.ConfigEntry{nil, {Key: "something_else"}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := metadataProxyURLFromConfig(tt.entries); got != tt.want {
				t.Fatalf("metadataProxyURLFromConfig() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestMetadataServerConfigure_RejectsInvalidProxyURL(t *testing.T) {
	server := &metadataServer{provider: provider.NewProvider()}

	err := server.configure(context.Background(), []*pluginv1.ConfigEntry{
		metadataProxyEntry(t, map[string]any{"enabled": true, "url": "metadata.example.org"}),
	})
	if err == nil {
		t.Fatal("configure() accepted a proxy URL without a scheme")
	}
}

func TestPersonDetailRecordFromResult_CanonicalizesPhotoPath(t *testing.T) {
	record, err := personDetailRecordFromResult(&metadata.PersonDetailResult{
		Name:           "Sigourney Weaver",
		SortName:       "Weaver, Sigourney",
		Bio:            "English biography",
		BirthDate:      "1949-10-08",
		Birthplace:     "New York City, New York, USA",
		PhotoPath:      "https://artworks.thetvdb.com/banners/persons/321.jpg",
		PhotoThumbhash: "thumbhash-123",
		ProviderIDs: map[string]string{
			"tvdb": "321",
			"imdb": "nm0000244",
		},
	})
	if err != nil {
		t.Fatalf("personDetailRecordFromResult() error = %v", err)
	}
	if record.GetPhotoPath() != "tvdb://banners/persons/321.jpg" {
		t.Fatalf("record.PhotoPath = %q, want tvdb canonical path", record.GetPhotoPath())
	}
	if record.GetPhotoThumbhash() != "thumbhash-123" {
		t.Fatalf("record.PhotoThumbhash = %q, want thumbhash-123", record.GetPhotoThumbhash())
	}
	if record.GetProviderIds().AsMap()["tvdb"] != "321" {
		t.Fatalf("record.ProviderIds[tvdb] = %#v", record.GetProviderIds().AsMap()["tvdb"])
	}
}

func mustStruct(t *testing.T, value map[string]any) *structpb.Struct {
	t.Helper()
	s, err := structpb.NewStruct(value)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestMainWiresManifestServers(t *testing.T) {
	originalServe := serveManifest
	t.Cleanup(func() { serveManifest = originalServe })

	called := false
	serveManifest = func(manifestBytes []byte, _ string, servers pluginsdkruntime.CapabilityServers, options ...pluginsdkruntime.ServeManifestOption) {
		called = true
		if len(manifestBytes) == 0 {
			t.Fatal("manifest bytes were empty")
		}
		if servers.MetadataProvider == nil || servers.ImageResolver == nil {
			t.Fatalf("missing capability servers: %#v", servers)
		}
		if len(options) != 2 {
			t.Fatalf("options = %d, want episode orders and configure", len(options))
		}
	}

	main()
	if !called {
		t.Fatal("serveManifest was not called")
	}
}

func TestMetadataServerRPCSurface(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/login":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"token": "t"}})
		case r.URL.Path == "/search":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": []map[string]any{{
				"name": "Show", "year": "2001", "tvdb_id": "100", "overview": "ov",
				"image_url":        "https://artworks.thetvdb.com/banners/poster.jpg",
				"primary_language": "eng",
			}}})
		case r.URL.Path == "/series/100/extended":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{
				"id": 100, "name": "Show", "overview": "ov", "originalLanguage": "eng", "year": "2001",
				"image":  "https://artworks.thetvdb.com/banners/poster.jpg",
				"status": map[string]any{"name": "Ended"},
				"genres": []map[string]any{{"name": "Drama"}},
				"artworks": []map[string]any{
					{"id": 1, "image": "https://artworks.thetvdb.com/banners/poster.jpg", "type": 2, "score": 100, "width": 1000, "height": 1500},
					{"id": 2, "image": "https://artworks.thetvdb.com/banners/fanart.jpg", "type": 3, "score": 80, "width": 1920, "height": 1080},
					{"id": 3, "image": "https://artworks.thetvdb.com/banners/logo.png", "type": 22, "score": 50, "width": 800, "height": 400},
				},
				"seasons":    []map[string]any{{"id": 200, "number": 1, "image": "https://artworks.thetvdb.com/banners/s1.jpg", "type": map[string]any{"id": 1}}},
				"characters": []map[string]any{{"personName": "Actor", "peopleId": 1, "peopleType": "Actor", "name": "Hero"}},
			}})
		case r.URL.Path == "/series/100/episodes/official":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{
				"series":   map[string]any{"id": 100, "originalLanguage": "eng"},
				"episodes": []map[string]any{{"id": 301, "name": "Pilot", "overview": "ep", "number": 1, "seasonNumber": 1, "runtime": 42, "image": "https://artworks.thetvdb.com/banners/still.jpg"}},
			}, "links": map[string]any{"next": nil}})
		case r.URL.Path == "/people/7/extended":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{
				"id": 7, "name": "Person", "image": "https://artworks.thetvdb.com/banners/persons/7.jpg",
				"birth": "1970-01-02", "birthPlace": "NY",
				"biographies": []map[string]any{{"language": "eng", "biography": "Bio"}},
				"remoteIds":   []map[string]any{{"type": 2, "id": "nm7", "sourceName": "IMDB"}},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := provider.NewClient("test-key", 1000)
	client.SetBaseURL(server.URL)
	ms := &metadataServer{provider: provider.NewProviderWithClient(client)}

	search, err := ms.Search(context.Background(), &pluginv1.SearchMetadataRequest{Query: "Show", ItemType: "series", Language: "en"})
	if err != nil || len(search.GetResults()) != 1 {
		t.Fatalf("Search %#v err=%v", search, err)
	}
	meta, err := ms.GetMetadata(context.Background(), &pluginv1.GetMetadataRequest{ProviderId: "100", ItemType: "series", Language: "en"})
	if err != nil || meta.GetItem() == nil {
		t.Fatalf("GetMetadata %#v err=%v", meta, err)
	}
	if meta.GetItem().GetPosterPath() == "" || len(meta.GetItem().GetPeople()) == 0 {
		t.Fatalf("item fields %#v", meta.GetItem())
	}
	person, err := ms.GetPersonDetail(context.Background(), &pluginv1.GetPersonDetailRequest{ProviderIds: mustStruct(t, map[string]any{"tvdb": "7"})})
	if err != nil || person.GetPerson() == nil {
		t.Fatalf("person %#v err=%v", person, err)
	}
	seasons, err := ms.GetSeasons(context.Background(), &pluginv1.GetSeasonsRequest{SeriesProviderId: "100"})
	if err != nil || len(seasons.GetSeasons()) != 1 {
		t.Fatalf("seasons %#v err=%v", seasons, err)
	}
	episodes, err := ms.GetEpisodes(context.Background(), &pluginv1.GetEpisodesRequest{SeriesProviderId: "100", SeasonNumber: 1})
	if err != nil || len(episodes.GetEpisodes()) != 1 {
		t.Fatalf("episodes %#v err=%v", episodes, err)
	}
	images, err := ms.GetImages(context.Background(), &pluginv1.GetImagesRequest{ProviderId: "100", ItemType: "series"})
	if err != nil || len(images.GetImages()) < 2 {
		t.Fatalf("images %#v err=%v", images, err)
	}
	urls, err := ms.ResolveImageURLs(context.Background(), &pluginv1.ResolveImageURLsRequest{
		Paths: []string{"banners/posters/x.jpg", ""}, Variant: "card",
	})
	if err != nil || urls.GetUrls()["banners/posters/x.jpg"] == "" {
		t.Fatalf("urls %#v err=%v", urls, err)
	}
	nilPerson, err := ms.GetPersonDetail(context.Background(), &pluginv1.GetPersonDetailRequest{})
	if err != nil || nilPerson.GetPerson() != nil {
		t.Fatalf("nil person %#v err=%v", nilPerson, err)
	}
	nilMeta, err := ms.GetMetadata(context.Background(), &pluginv1.GetMetadataRequest{ItemType: "series"})
	if err != nil || (nilMeta != nil && nilMeta.GetItem() != nil) {
		t.Fatalf("nil meta %#v err=%v", nilMeta, err)
	}
}

func TestMetadataServerPropagatesProviderErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/login" {
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"token": "t"}})
			return
		}
		http.Error(w, "provider failed", http.StatusBadRequest)
	}))
	defer server.Close()

	client := provider.NewClient("test-key", 1000)
	client.SetBaseURL(server.URL)
	ms := &metadataServer{provider: provider.NewProviderWithClient(client)}

	if _, err := ms.Search(context.Background(), &pluginv1.SearchMetadataRequest{Query: "x", ItemType: "series"}); err == nil {
		t.Fatal("expected search error")
	}
	if _, err := ms.GetMetadata(context.Background(), &pluginv1.GetMetadataRequest{ProviderId: "1", ItemType: "series"}); err == nil {
		t.Fatal("expected metadata error")
	}
	if _, err := ms.GetPersonDetail(context.Background(), &pluginv1.GetPersonDetailRequest{
		ProviderIds: mustStruct(t, map[string]any{"tvdb": "1"}),
	}); err == nil {
		t.Fatal("expected person detail error")
	}
	if _, err := ms.GetSeasons(context.Background(), &pluginv1.GetSeasonsRequest{SeriesProviderId: "1"}); err == nil {
		t.Fatal("expected seasons error")
	}
	if _, err := ms.GetEpisodes(context.Background(), &pluginv1.GetEpisodesRequest{SeriesProviderId: "1", SeasonNumber: 1}); err == nil {
		t.Fatal("expected episodes error")
	}
	if _, err := ms.GetImages(context.Background(), &pluginv1.GetImagesRequest{ProviderId: "1", ItemType: "series"}); err == nil {
		t.Fatal("expected images error")
	}
}

func TestRecordConvertersRejectInvalidProviderIDKeys(t *testing.T) {
	badIDs := map[string]string{string([]byte{0xff}): "bad"}
	if _, err := metadataItemFromResult(&metadata.MetadataResult{ProviderIDs: badIDs}, "series"); err == nil {
		t.Fatal("expected metadata item conversion error")
	}
	if _, err := personDetailRecordFromResult(&metadata.PersonDetailResult{ProviderIDs: badIDs}); err == nil {
		t.Fatal("expected person detail conversion error")
	}
}

func TestMainHelpers(t *testing.T) {
	if tvdbCanonicalPath("") != "" || tvdbThumbnailURL("noext") != "noext" {
		t.Fatal("path helpers")
	}
	aliases := aliasesToProto([]metadata.TitleAlias{{Title: " "}, {Title: "A", Language: "en", Kind: "alternate"}})
	if len(aliases) != 1 {
		t.Fatal(aliases)
	}
	if peopleToRecords(nil) != nil {
		t.Fatal("nil people")
	}
	people := peopleToRecords([]models.ItemPerson{{Person: models.Person{Name: "N", TvdbID: "1"}, Kind: models.PersonKindActor}})
	if len(people) != 1 {
		t.Fatal(people)
	}
	if stringMapFromStruct(nil) == nil {
		t.Fatal("nil map")
	}
	ids := providerIDsFromProto(mustStruct(t, map[string]any{"imdb": "tt1"}), "tvdb", "100")
	if ids["tvdb"] != "100" || ids["imdb"] != "tt1" {
		t.Fatal(ids)
	}
	_ = metadataRequestFromProto(&pluginv1.GetMetadataRequest{ProviderId: "1", ItemType: "movie", Language: "en", FilePath: "/x"}, "tvdb")
	_ = personDetailRequestFromProto(&pluginv1.GetPersonDetailRequest{Language: "en"})
	_ = seasonsRequestFromProto(&pluginv1.GetSeasonsRequest{SeriesProviderId: "1"}, "tvdb")
	_ = episodesRequestFromProto(&pluginv1.GetEpisodesRequest{SeriesProviderId: "1", SeasonNumber: 2}, "tvdb")
	_ = imageRequestFromProto(&pluginv1.GetImagesRequest{ProviderId: "1", ItemType: "movie"}, "tvdb")
	if s, err := stringStruct(nil); err != nil || s != nil {
		t.Fatal(s, err)
	}
	if s, err := stringStruct(map[string]string{"a": ""}); err != nil || s != nil {
		t.Fatal(s, err)
	}
	if structFromMap(nil) != nil {
		t.Fatal("structFromMap")
	}
	if ratingsStruct(metadata.Ratings{IMDB: 1, TMDB: 2, RTCritic: 3, RTAudience: 4}) == nil {
		t.Fatal("ratings")
	}
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic")
		}
	}()
	_ = structFromMap(map[string]any{"bad": make(chan int)})
}

func TestEpisodeOrderingUnknownToSeriesIsNotFound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/login":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"token": "t"}})
		case "/series/500/extended":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{
				"id": 500,
				"seasons": []map[string]any{
					{"id": 11, "number": 1, "type": map[string]any{"id": 1, "type": "official", "name": "Aired Order"}},
				},
			}})
		default:
			t.Errorf("unexpected request: %s", r.URL.String())
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := provider.NewClient("test-key", 1000)
	client.SetBaseURL(server.URL)
	ms := &metadataServer{provider: provider.NewProviderWithClient(client)}

	_, err := ms.GetSeasons(context.Background(), &pluginv1.GetSeasonsRequest{SeriesProviderId: "500", Ordering: "dvd"})
	if status.Code(err) != codes.NotFound {
		t.Errorf("GetSeasons error = %v, want NOT_FOUND", err)
	}
	_, err = ms.GetEpisodes(context.Background(), &pluginv1.GetEpisodesRequest{SeriesProviderId: "500", SeasonNumber: 1, Ordering: "dvd"})
	if status.Code(err) != codes.NotFound {
		t.Errorf("GetEpisodes error = %v, want NOT_FOUND", err)
	}
}
