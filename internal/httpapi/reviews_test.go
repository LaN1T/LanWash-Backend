package httpapi_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/mixelka75/lanwash-backend/internal/domain"
)

func TestOwnerReviewReplyIsPublicAndAuthorized(t *testing.T) {
	e := setup(t, testGateway)
	w := e.onboard()
	clientID := *e.snapshot(w.client).CurrentUserID
	if _, err := e.pool.Exec(context.Background(), `insert into reviews (id, wash_id, author, rating, created_at, text, user_id)
		values ('review-owner-reply', $1, 'Анна', 5, $2, 'Всё понравилось', $3)`, w.washID, start, clientID); err != nil {
		t.Fatal(err)
	}
	var reviews []domain.Review
	e.must(http.MethodGet, "/v1/reviews", w.owner, nil, &reviews)
	if len(reviews) != 1 || reviews[0].ReplyText != "" {
		t.Fatalf("owner reviews: %+v", reviews)
	}
	if code := e.call(http.MethodPut, "/v1/reviews/review-owner-reply/reply", w.client, map[string]string{"text": "Не мой ответ"}, nil); code != http.StatusForbidden {
		t.Fatalf("client replied to a review: HTTP %d", code)
	}
	if code := e.call(http.MethodPut, "/v1/reviews/review-owner-reply/reply", w.owner, map[string]string{"text": " "}, nil); code != http.StatusBadRequest {
		t.Fatalf("empty reply accepted: HTTP %d", code)
	}

	var replied domain.Review
	e.must(http.MethodPut, "/v1/reviews/review-owner-reply/reply", w.owner, map[string]string{"text": "Спасибо за отзыв!"}, &replied)
	if replied.ReplyText != "Спасибо за отзыв!" || replied.ReplyAt == nil || replied.ReplyBy == "" {
		t.Fatalf("reply: %+v", replied)
	}
	reviews = nil
	e.must(http.MethodGet, "/v1/washes/"+w.washID+"/reviews", "", nil, &reviews)
	if len(reviews) != 1 || reviews[0].ReplyText != "Спасибо за отзыв!" {
		t.Fatalf("public reply: %+v", reviews)
	}
}
