package permtable

import (
	"context"
	"errors"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/smithy-go"
)

// Pause waits for a time, or until ctx ends: then it returns the error of ctx.
type Pause func(ctx context.Context, wait time.Duration) error

// Sleep is the Pause of a real run: it waits on a timer.
func Sleep(ctx context.Context, wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// AWS refuses calls above the rate of an API with a throttling error, for example
// "Throttling: Rate exceeded" from IAM. The clients of the AWS SDK try a call three times;
// a throttled call then waits FirstWait, twice as long after each further throttling, and
// gives up after Attempts calls.
const (
	Attempts  = 6
	FirstWait = time.Second
)

// Throttled tells whether AWS refused a call because of its rate.
func Throttled(err error) bool {
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	_, found := retry.DefaultThrottleErrorCodes[apiErr.ErrorCode()]
	return found
}

// retryThrottled makes a call and makes it again while AWS throttles it, with a longer
// pause each time. A nil pause is Sleep.
func retryThrottled[T any](ctx context.Context, pause Pause, call func() (T, error)) (T, error) {
	if pause == nil {
		pause = Sleep
	}
	wait := FirstWait
	for attempt := 1; ; attempt++ {
		result, err := call()
		if err == nil || !Throttled(err) || attempt == Attempts {
			return result, err
		}
		if err := pause(ctx, wait); err != nil {
			var none T
			return none, err
		}
		wait *= 2
	}
}
