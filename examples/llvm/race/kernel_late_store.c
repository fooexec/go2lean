/* The shape of ov8865's state->streaming, in the driver's own names.
 *
 * ov8865_s_stream() takes sensor->mutex, programs the sensor, unlocks, and
 * only then stores state->streaming; ov8865_suspend() and ov8865_resume()
 * read that flag under the same mutex. The store is not ordered by the
 * unlock that precedes it, so the locked reads race with it. This is the
 * shape ov5648 had before its fix moved the store inside the mutex;
 * ov8865 still has it at v7.4.0-rc7.
 */
#include "g2l_kernel.h"

struct ov8865_state {
  bool streaming;
};

struct ov8865_sensor {
  struct mutex mutex;
  struct ov8865_state state;
  int hw_ops;
  bool power_on;
};

static int ov8865_sw_standby(struct ov8865_sensor *sensor, bool standby) {
  sensor->hw_ops++;
  (void)standby;
  return 0;
}

static int ov8865_sensor_power(struct ov8865_sensor *sensor, bool on) {
  sensor->power_on = on;
  return 0;
}

static int ov8865_s_stream(struct ov8865_sensor *sensor, int enable) {
  struct ov8865_state *state = &sensor->state;
  int ret;

  mutex_lock(&sensor->mutex);

  ret = ov8865_sw_standby(sensor, !enable);

  mutex_unlock(&sensor->mutex);

  if (!ret)
    state->streaming = enable; /* outside the mutex */

  return ret;
}

static int ov8865_suspend(struct ov8865_sensor *sensor) {
  struct ov8865_state *state = &sensor->state;

  mutex_lock(&sensor->mutex);

  if (state->streaming)
    ov8865_sw_standby(sensor, true);
  ov8865_sensor_power(sensor, false);

  mutex_unlock(&sensor->mutex);

  return 0;
}

static struct ov8865_sensor sensor;

static void *stream_off(void *arg) {
  (void)arg;
  return (void *)(long)ov8865_s_stream(&sensor, 0);
}

static void *suspend(void *arg) {
  (void)arg;
  return (void *)(long)ov8865_suspend(&sensor);
}

int main(void) {
  g2l_thread_t a, b;

  mutex_init(&sensor.mutex);
  sensor.state.streaming = true;
  g2l_thread_create(&a, stream_off, 0);
  g2l_thread_create(&b, suspend, 0);
  g2l_thread_join(&a);
  g2l_thread_join(&b);
  return sensor.state.streaming;
}
