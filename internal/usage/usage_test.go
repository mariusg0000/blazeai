package usage

import (
	"reflect"
	"testing"
)

func TestExtract(t *testing.T) {
	tests := []struct {
		name   string
		raw    string
		want   *Usage
		wantOK bool
	}{
		{
			name: "malformed JSON",
			raw:  `{"usage":`,
		},
		{
			name: "valid JSON without usage",
			raw:  `{"id":"x"}`,
		},
		{
			name:   "empty usage object",
			raw:    `{"usage":{}}`,
			want:   &Usage{CacheStatus: "unknown"},
			wantOK: true,
		},
		{
			name: "response.usage nesting",
			raw:  `{"response":{"usage":{"input_tokens":12,"output_tokens":4,"total_tokens":16,"input_tokens_details":{"cached_tokens":9}}}}`,
			want: &Usage{
				PromptTokens: 12, CompletionTokens: 4, TotalTokens: 16,
				CachedTokens: 9, UncachedInputTokens: 3, CacheStatus: "hit",
			},
			wantOK: true,
		},
		{
			name:   "negative fields clamped to zero",
			raw:    `{"usage":{"prompt_tokens":-5,"completion_tokens":-3,"total_tokens":-9,"prompt_cache_hit_tokens":-1,"prompt_cache_miss_tokens":-2}}`,
			want:   &Usage{CacheStatus: "unknown"},
			wantOK: true,
		},
		{
			name: "negative prompt falls back to input_tokens and negative details to zero",
			raw:  `{"usage":{"prompt_tokens":-5,"input_tokens":100,"completion_tokens":-3,"output_tokens":20,"total_tokens":-1,"input_tokens_details":{"cached_tokens":-10,"cache_write_tokens":-2},"completion_tokens_details":{"reasoning_tokens":-7}}}`,
			want: &Usage{
				PromptTokens: 100, CompletionTokens: 20, TotalTokens: 0,
				CachedTokens: 0, UncachedInputTokens: 100, CacheWriteTokens: 0,
				ReasoningTokens: 0, CacheStatus: "miss",
			},
			wantOK: true,
		},
		{
			name: "cached greater than input is clamped and uncached is zero",
			raw:  `{"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"input_tokens_details":{"cached_tokens":25,"cache_write_tokens":3}}}`,
			want: &Usage{
				PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15,
				CachedTokens: 10, UncachedInputTokens: 0, CacheWriteTokens: 3,
				CacheStatus: "hit",
			},
			wantOK: true,
		},
		{
			name: "cached kept when input is zero",
			raw:  `{"usage":{"completion_tokens":5,"input_tokens_details":{"cached_tokens":7}}}`,
			want: &Usage{
				PromptTokens: 0, CompletionTokens: 5,
				CachedTokens: 7, UncachedInputTokens: 0, CacheStatus: "hit",
			},
			wantOK: true,
		},
		{
			name: "second details block wins when first is zero",
			raw:  `{"usage":{"prompt_tokens":100,"completion_tokens":10,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":0},"prompt_tokens_details":{"cached_tokens":30,"cache_write_tokens":7}}}`,
			want: &Usage{
				PromptTokens: 100, CompletionTokens: 10,
				CachedTokens: 30, UncachedInputTokens: 70, CacheWriteTokens: 7,
				CacheStatus: "hit",
			},
			wantOK: true,
		},
		{
			name: "first positive details block wins",
			raw:  `{"usage":{"prompt_tokens":100,"input_tokens_details":{"cached_tokens":10,"cache_write_tokens":1},"prompt_tokens_details":{"cached_tokens":99,"cache_write_tokens":9}}}`,
			want: &Usage{
				PromptTokens: 100, CachedTokens: 10, UncachedInputTokens: 90,
				CacheWriteTokens: 1, CacheStatus: "hit",
			},
			wantOK: true,
		},
		{
			name: "cache-write-only second details block wins",
			raw:  `{"usage":{"prompt_tokens":60,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":0},"prompt_tokens_details":{"cached_tokens":0,"cache_write_tokens":6}}}`,
			want: &Usage{
				PromptTokens: 60, CachedTokens: 0, UncachedInputTokens: 60,
				CacheWriteTokens: 6, CacheStatus: "miss",
			},
			wantOK: true,
		},
		{
			name: "both details blocks zero keeps cache presence",
			raw:  `{"usage":{"prompt_tokens":50,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":0},"prompt_tokens_details":{"cached_tokens":0,"cache_write_tokens":0}}}`,
			want: &Usage{
				PromptTokens: 50, CachedTokens: 0, UncachedInputTokens: 50,
				CacheStatus: "miss",
			},
			wantOK: true,
		},
		{
			name: "only input_tokens alias set",
			raw:  `{"usage":{"input_tokens":80,"output_tokens":15,"total_tokens":95}}`,
			want: &Usage{
				PromptTokens: 80, CompletionTokens: 15, TotalTokens: 95,
				CacheStatus: "unknown",
			},
			wantOK: true,
		},
		{
			name: "prompt_tokens wins over input_tokens",
			raw:  `{"usage":{"prompt_tokens":100,"input_tokens":80,"completion_tokens":40,"output_tokens":15,"total_tokens":140}}`,
			want: &Usage{
				PromptTokens: 100, CompletionTokens: 40, TotalTokens: 140,
				CacheStatus: "unknown",
			},
			wantOK: true,
		},
		{
			name: "prompt cache hit and miss path",
			raw:  `{"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,"prompt_cache_hit_tokens":10,"prompt_cache_miss_tokens":75}}`,
			want: &Usage{
				PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120,
				CachedTokens: 10, UncachedInputTokens: 75, CacheStatus: "hit",
			},
			wantOK: true,
		},
		{
			name: "cache miss wins over derived uncached with details",
			raw:  `{"usage":{"prompt_tokens":100,"input_tokens_details":{"cached_tokens":30},"prompt_cache_miss_tokens":75}}`,
			want: &Usage{
				PromptTokens: 100, CachedTokens: 30, UncachedInputTokens: 75,
				CacheStatus: "hit",
			},
			wantOK: true,
		},
		{
			name: "reasoning is max of completion and output details",
			raw:  `{"usage":{"prompt_tokens":10,"completion_tokens_details":{"reasoning_tokens":5},"output_tokens_details":{"reasoning_tokens":12}}}`,
			want: &Usage{
				PromptTokens: 10, ReasoningTokens: 12, CacheStatus: "unknown",
			},
			wantOK: true,
		},
		{
			name: "reasoning keeps larger completion details",
			raw:  `{"usage":{"prompt_tokens":10,"completion_tokens_details":{"reasoning_tokens":20},"output_tokens_details":{"reasoning_tokens":12}}}`,
			want: &Usage{
				PromptTokens: 10, ReasoningTokens: 20, CacheStatus: "unknown",
			},
			wantOK: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := Extract([]byte(tc.raw))
			if ok != tc.wantOK {
				t.Fatalf("Extract() ok = %v, want %v (usage %#v)", ok, tc.wantOK, got)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Extract() = %#v, want %#v", got, tc.want)
			}
		})
	}
}
