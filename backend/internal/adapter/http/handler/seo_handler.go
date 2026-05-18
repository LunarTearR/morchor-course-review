package handler

import (
	"encoding/xml"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"cmu-review-backend/internal/domain/repository"
)

// SEOHandler serves /sitemap.xml and /robots.txt so search engines can
// discover every course URL. Generated live from the course repository;
// no separate batch job needed.
type SEOHandler struct {
	courses  repository.CourseRepository
	siteBase string
}

func NewSEOHandler(courses repository.CourseRepository, siteBase string) *SEOHandler {
	return &SEOHandler{
		courses:  courses,
		siteBase: strings.TrimRight(siteBase, "/"),
	}
}

func (h *SEOHandler) base(c *gin.Context) string {
	if h.siteBase != "" {
		return h.siteBase
	}
	scheme := "https"
	if c.Request.TLS == nil && c.GetHeader("X-Forwarded-Proto") == "" {
		scheme = "http"
	}
	if p := c.GetHeader("X-Forwarded-Proto"); p != "" {
		scheme = p
	}
	host := c.GetHeader("X-Forwarded-Host")
	if host == "" {
		host = c.Request.Host
	}
	return fmt.Sprintf("%s://%s", scheme, host)
}

func (h *SEOHandler) Robots(c *gin.Context) {
	base := h.base(c)
	body := "User-agent: *\nAllow: /\nDisallow: /api/\nSitemap: " + base + "/sitemap.xml\n"
	c.Header("Cache-Control", "public, max-age=86400")
	c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(body))
}

type sitemapURL struct {
	XMLName    xml.Name `xml:"url"`
	Loc        string   `xml:"loc"`
	LastMod    string   `xml:"lastmod,omitempty"`
	ChangeFreq string   `xml:"changefreq,omitempty"`
	Priority   string   `xml:"priority,omitempty"`
}

type urlSet struct {
	XMLName xml.Name     `xml:"urlset"`
	XMLNS   string       `xml:"xmlns,attr"`
	URLs    []sitemapURL `xml:"url"`
}

func (h *SEOHandler) Sitemap(c *gin.Context) {
	courses, _, err := h.courses.List(c.Request.Context(), repository.CourseListOpts{
		Limit:  5000,
		Offset: 0,
		SortBy: "code",
	})
	if err != nil {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}

	base := h.base(c)
	now := time.Now().UTC().Format("2006-01-02")

	set := urlSet{
		XMLNS: "http://www.sitemaps.org/schemas/sitemap/0.9",
		URLs: []sitemapURL{
			{Loc: base + "/", ChangeFreq: "daily", Priority: "1.0"},
			{Loc: base + "/search", ChangeFreq: "daily", Priority: "0.7"},
			{Loc: base + "/discover", ChangeFreq: "weekly", Priority: "0.6"},
		},
	}
	for _, co := range courses {
		set.URLs = append(set.URLs, sitemapURL{
			Loc:        fmt.Sprintf("%s/courses/%d", base, co.ID),
			LastMod:    now,
			ChangeFreq: "weekly",
			Priority:   "0.8",
		})
	}

	body, err := xml.MarshalIndent(set, "", "  ")
	if err != nil {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}

	c.Header("Cache-Control", "public, max-age=3600")
	c.Data(http.StatusOK, "application/xml; charset=utf-8",
		append([]byte(xml.Header), body...))
}
