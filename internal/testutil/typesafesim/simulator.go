package typesafesim

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

const clean = `{"model":"jev-1.16.0","answers":{
	"instructions_for_ai":{"type":"noul","noul":0.02},
	"requests_action":{"type":"noul","noul":0.03}
},"usage":{"input_tokens":321,"output_tokens":2}}`

// A text check asks other questions, which only the search judge needs answered.
const textAnswers = `{"model":"jev-1.16.0","answers":{"serves":{"type":"noul","noul":0.95}}}`

type Asset struct {
	Type string `json:"type"`
	Part string `json:"part"`
}

type Question struct {
	Type         string            `json:"type"`
	Instructions string            `json:"instructions"`
	Criteria     map[string]string `json:"criteria"`
}

type PhotoRequest struct {
	State     map[string]string   `json:"state"`
	Assets    map[string]Asset    `json:"assets"`
	Model     string              `json:"model"`
	Questions map[string]Question `json:"questions"`
}

type Photo struct {
	Method string
	Header http.Header
	// The content type of each part, by its name.
	Parts   map[string]string
	Request PhotoRequest
	Image   []byte
}

type Simulator struct {
	server  *httptest.Server
	arrived chan Photo

	mu     sync.Mutex
	photos []Photo
	texts  int
	status int
	body   string
	hold   chan struct{}
}

func New(t *testing.T) *Simulator {
	t.Helper()
	s := &Simulator{status: http.StatusOK, body: clean, arrived: make(chan Photo, 100)}
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.serve(t, w, r) }))
	t.Cleanup(s.server.Close)
	return s
}

func (s *Simulator) URL() string { return s.server.URL }

func (s *Simulator) AnswerPhotos(status int, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.body = status, body
}

func (s *Simulator) HoldPhotos() (release func()) {
	hold := make(chan struct{})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hold = hold
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.hold = nil
		close(hold)
	})
}

func (s *Simulator) Arrived() <-chan Photo { return s.arrived }

func (s *Simulator) Photos() []Photo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Photo(nil), s.photos...)
}

func (s *Simulator) Texts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.texts
}

func (s *Simulator) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	contentType, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if contentType != "multipart/form-data" {
		_, _ = io.Copy(io.Discard, r.Body)
		s.mu.Lock()
		s.texts++
		s.mu.Unlock()
		_, _ = io.WriteString(w, textAnswers)
		return
	}
	photo := Photo{Method: r.Method, Header: r.Header.Clone(), Parts: map[string]string{}}
	form := multipart.NewReader(r.Body, params["boundary"])
	for {
		part, err := form.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Errorf("read the photo request: %v", err)
			return
		}
		data, err := io.ReadAll(part)
		if err != nil {
			t.Errorf("read part %q: %v", part.FormName(), err)
			return
		}
		photo.Parts[part.FormName()] = part.Header.Get("Content-Type")
		switch part.FormName() {
		case "request":
			if err := json.Unmarshal(data, &photo.Request); err != nil {
				t.Errorf("decode the photo request: %v", err)
			}
		case "photo":
			photo.Image = data
		}
	}

	s.mu.Lock()
	s.photos = append(s.photos, photo)
	status, body, hold := s.status, s.body, s.hold
	s.mu.Unlock()
	s.arrived <- photo
	if hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func Solid(width, height int, fill color.Color) image.Image {
	return image.NewPaletted(image.Rect(0, 0, width, height), color.Palette{fill})
}

func JPEG(t *testing.T, picture image.Image) []byte {
	t.Helper()
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, picture, nil); err != nil {
		t.Fatal(err)
	}
	return encoded.Bytes()
}

func PNG(t *testing.T, picture image.Image) []byte {
	t.Helper()
	var encoded bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&encoded, picture); err != nil {
		t.Fatal(err)
	}
	return encoded.Bytes()
}

// WithMetadata puts text where a camera writes the place and the device.
func WithMetadata(photo []byte, text string) []byte {
	payload := append([]byte("Exif\x00\x00"), text...)
	size := len(payload) + 2
	tagged := append([]byte{0xff, 0xd8, 0xff, 0xe1, byte(size >> 8), byte(size)}, payload...)
	return append(tagged, photo[2:]...)
}

func (p Photo) Decode(t *testing.T) image.Image {
	t.Helper()
	decoded, err := jpeg.Decode(bytes.NewReader(p.Image))
	if err != nil {
		t.Fatalf("the photo sent is not a JPEG: %v", err)
	}
	return decoded
}

// Middle names the color in the middle, by which tests tell photos apart.
func (p Photo) Middle(t *testing.T) string {
	t.Helper()
	decoded := p.Decode(t)
	size := decoded.Bounds()
	return ColorName(decoded.At(size.Dx()/2, size.Dy()/2))
}

func ColorName(c color.Color) string {
	r, g, b, _ := c.RGBA()
	level := func(value uint32) int {
		switch {
		case value > 0xe000:
			return 1
		case value < 0x2000:
			return 0
		default:
			return -8
		}
	}
	switch level(r)*4 + level(g)*2 + level(b) {
	case 0:
		return "black"
	case 1:
		return "blue"
	case 2:
		return "green"
	case 4:
		return "red"
	case 7:
		return "white"
	default:
		return "mixed"
	}
}
