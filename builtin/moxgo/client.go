package moxgo

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// client calls a moxgo server's InferenceService over the Connect protocol
// with JSON, which every Connect handler accepts. Hand-written so hydris
// does not depend on moxgo's module for three messages.
type client struct {
	baseURL string
	http    *http.Client
}

func newClient(baseURL string) *client {
	if !strings.Contains(baseURL, "://") {
		baseURL = "http://" + baseURL
	}
	return &client{baseURL: strings.TrimRight(baseURL, "/"), http: http.DefaultClient}
}

// The JSON mapping of gomax.v1 messages (protojson: lowerCamelCase names,
// bytes as base64, which encoding/json does for []byte).

type predictRequest struct {
	Model  string         `json:"model"`
	Inputs []predictInput `json:"inputs"`
}

type predictInput struct {
	Name      string `json:"name"`
	FileBytes []byte `json:"fileBytes"`
}

type predictResponse struct {
	InferenceTimeMs float64        `json:"inferenceTimeMs"`
	Outputs         []outputResult `json:"outputs"`
}

type outputResult struct {
	Name       string `json:"name"`
	Detections *struct {
		Items []detection `json:"items"`
	} `json:"detections"`
	Classifications *struct {
		Items []classification `json:"items"`
	} `json:"classifications"`
}

// detection is a box in pixels of the image sent: corners x1,y1 to x2,y2.
type detection struct {
	Label      string  `json:"label"`
	ClassID    int32   `json:"classId"`
	Confidence float32 `json:"confidence"`
	X1         float32 `json:"x1"`
	Y1         float32 `json:"y1"`
	X2         float32 `json:"x2"`
	Y2         float32 `json:"y2"`
	// Mask is the object's pixels, from a segmentation model; nil otherwise
	Mask *mask `json:"mask,omitempty"`
}

// mask is moxgo's Mask: width×height bits from (x, y), row-major, the
// first pixel in the most significant bit, as pb.ImageMask.
type mask struct {
	X      uint32 `json:"x"`
	Y      uint32 `json:"y"`
	Width  uint32 `json:"width"`
	Height uint32 `json:"height"`
	Bits   []byte `json:"bits"`
}

// connectError is the body of a failed Connect unary call.
type connectError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// provider is the execution provider model runs on in the moxgo server
// (its Ps), "" while it is not running.
func (c *client) provider(ctx context.Context, model string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/gomax.v1.InferenceService/Ps", strings.NewReader("{}"))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("moxgo ps: http %d", resp.StatusCode)
	}
	var ps struct {
		Models []struct {
			Name string `json:"name"`
			EP   string `json:"ep"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ps); err != nil {
		return "", fmt.Errorf("moxgo ps: %w", err)
	}
	name := strings.TrimSuffix(model, ":latest")
	for _, m := range ps.Models {
		if m.Name == name {
			return m.EP, nil
		}
	}
	return "", nil
}

// call posts a Connect unary request and decodes its response into out.
func (c *client) call(ctx context.Context, method string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/gomax.v1.InferenceService/"+method, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		var ce connectError
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&ce)
		if ce.Message != "" {
			return fmt.Errorf("moxgo %s: %s: %s", method, ce.Code, ce.Message)
		}
		return fmt.Errorf("moxgo %s: http %d", method, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(out)
}

// input is the first input of model, from the server's List.
func (c *client) input(ctx context.Context, model string) (modelInput, error) {
	var list struct {
		Models []struct {
			Name   string `json:"name"`
			Inputs []struct {
				Type   string            `json:"type"`
				Params map[string]string `json:"params"`
			} `json:"inputs"`
		} `json:"models"`
	}
	if err := c.call(ctx, "List", struct{}{}, &list); err != nil {
		return modelInput{}, err
	}
	name := strings.TrimSuffix(model, ":latest")
	for _, m := range list.Models {
		if m.Name != name || len(m.Inputs) == 0 {
			continue
		}
		in := modelInput{Type: m.Inputs[0].Type}
		in.SampleRate, _ = strconv.Atoi(m.Inputs[0].Params["sample_rate"])
		in.Chunk, _ = strconv.ParseFloat(m.Inputs[0].Params["chunk"], 64)
		return in, nil
	}
	// not listed (not pulled yet, say): taken to be an image model
	return modelInput{Type: "image"}, nil
}

// classify runs an audio model on one clip and returns the classifications
// of all its classification outputs.
func (c *client) classify(ctx context.Context, model string, clip []byte) ([]classification, float64, error) {
	var resp predictResponse
	if err := c.call(ctx, "Predict", predictRequest{Model: model, Inputs: []predictInput{{Name: "audio", FileBytes: clip}}}, &resp); err != nil {
		return nil, 0, err
	}
	var out []classification
	has := false
	for _, o := range resp.Outputs {
		if o.Classifications == nil {
			continue
		}
		has = true
		out = append(out, o.Classifications.Items...)
	}
	if !has {
		return nil, 0, fmt.Errorf("moxgo: model %q has no classification output", model)
	}
	return out, resp.InferenceTimeMs, nil
}

// detect runs model on one encoded image (JPEG, PNG, ...) and returns the
// detections of all its detection outputs. moxgo matches a request with a
// single input to the model's only input, whatever its name; a "prompt"
// input is used by open-vocabulary models and ignored by the others.
func (c *client) detect(ctx context.Context, model string, prompts []string, image []byte) ([]detection, float64, error) {
	inputs := []predictInput{{Name: "image", FileBytes: image}}
	if len(prompts) > 0 {
		inputs = append(inputs, predictInput{Name: "prompt", FileBytes: []byte(strings.Join(prompts, ","))})
	}
	body, err := json.Marshal(predictRequest{Model: model, Inputs: inputs})
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/gomax.v1.InferenceService/Predict", bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode != http.StatusOK {
		var ce connectError
		if json.Unmarshal(data, &ce) == nil && ce.Message != "" {
			return nil, 0, fmt.Errorf("moxgo: %s: %s", ce.Code, ce.Message)
		}
		return nil, 0, fmt.Errorf("moxgo: http %d", resp.StatusCode)
	}
	var pr predictResponse
	if err := json.Unmarshal(data, &pr); err != nil {
		return nil, 0, fmt.Errorf("moxgo: decode response: %w", err)
	}
	var out []detection
	hasDetections := false
	for _, o := range pr.Outputs {
		if o.Detections != nil {
			hasDetections = true
			out = append(out, o.Detections.Items...)
		}
	}
	if !hasDetections {
		return nil, 0, fmt.Errorf("moxgo: model %q has no detection output", model)
	}
	return out, pr.InferenceTimeMs, nil
}
