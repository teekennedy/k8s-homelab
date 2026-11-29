package provisioner

import (
	"context"
	"errors"
	"fmt"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	usersKey  = "users.json"
	ledgerKey = "ledger.json"
)

// ErrConflict means the state changed after it was loaded.
var ErrConflict = errors.New("state changed since it was loaded")

// Kube keeps the state in a ConfigMap and watches for bootstrap Jobs.
type Kube struct {
	Client    kubernetes.Interface
	Namespace string
	ConfigMap string
	// JobPrefix starts the name of every bootstrap Job, including manual runs.
	JobPrefix string
}

// Load reads the state.
func (k *Kube) Load(ctx context.Context) (*State, error) {
	cm, err := k.Client.CoreV1().ConfigMaps(k.Namespace).Get(ctx, k.ConfigMap, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("reading ConfigMap %s: %w", k.ConfigMap, err)
	}
	if _, ok := cm.Data[usersKey]; !ok {
		return nil, fmt.Errorf("ConfigMap %s has no %s", k.ConfigMap, usersKey)
	}
	return ParseState(cm.Data[usersKey], cm.Data[ledgerKey], cm.ResourceVersion)
}

// Save writes both files in one update. It returns ErrConflict if the
// ConfigMap has changed since the state was loaded.
func (k *Kube) Save(ctx context.Context, s *State) error {
	users, ledger, err := s.Encode()
	if err != nil {
		return err
	}
	configMaps := k.Client.CoreV1().ConfigMaps(k.Namespace)
	// Get it again to keep its labels and annotations.
	cm, err := configMaps.Get(ctx, k.ConfigMap, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("reading ConfigMap %s: %w", k.ConfigMap, err)
	}
	if cm.ResourceVersion != s.Version {
		return ErrConflict
	}
	if cm.Data == nil {
		cm.Data = map[string]string{}
	}
	cm.Data[usersKey], cm.Data[ledgerKey] = users, ledger
	_, err = configMaps.Update(ctx, cm, metav1.UpdateOptions{})
	if apierrors.IsConflict(err) {
		return ErrConflict
	}
	if err != nil {
		return fmt.Errorf("updating ConfigMap %s: %w", k.ConfigMap, err)
	}
	return nil
}

// BootstrapActive reports whether any bootstrap Job hasn't finished. That Job
// may have an older copy of the users, and would delete any it doesn't list.
func (k *Kube) BootstrapActive(ctx context.Context) (bool, error) {
	jobs, err := k.Client.BatchV1().Jobs(k.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, fmt.Errorf("listing Jobs: %w", err)
	}
	for i := range jobs.Items {
		if strings.HasPrefix(jobs.Items[i].Name, k.JobPrefix) && !finished(&jobs.Items[i]) {
			return true, nil
		}
	}
	return false, nil
}

func finished(job *batchv1.Job) bool {
	for _, c := range job.Status.Conditions {
		if (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}
